package securitybundle

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/event"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/routing"
	"github.com/MakFly/symfony-go/security"
	"github.com/MakFly/symfony-go/security/passwordhasher"
)

// Bundle is the SecurityBundle. Register it after the FrameworkBundle in
// config/bundles.go.
type Bundle struct {
	configure []func(*Config)
	config    *Config
}

// New creates the SecurityBundle. Symfony: config/packages/security.php.
func New(configure ...func(*Config)) *Bundle {
	return &Bundle{configure: configure}
}

// BundleName is the name of the bundle, for framework.Requirer.
const BundleName = "SecurityBundle"

// Name implements framework.Bundle.
func (*Bundle) Name() string { return BundleName }

// Requires implements framework.Requirer.
func (*Bundle) Requires() []string { return []string{framework.BundleName} }

// helper adapts the security component to framework.Security, which the
// controller and template helpers use. Symfony: the Security helper service.
type helper struct {
	checker *security.AuthorizationChecker
}

func (h *helper) User(ctx context.Context) framework.User {
	if user := security.TokenFromContext(ctx).User(); user != nil {
		return user
	}
	return nil
}

func (h *helper) IsGranted(ctx context.Context, attribute string, subject any) bool {
	return h.checker.IsGranted(ctx, attribute, subject)
}

func (h *helper) DenyAccessUnlessGranted(ctx context.Context, attribute string, subject any) error {
	return h.checker.DenyAccessUnlessGranted(ctx, attribute, subject)
}

// Build implements framework.Bundle.
func (sb *Bundle) Build(b *di.Builder, k *framework.Kernel) error {
	cfg := &Config{}
	for _, configure := range sb.configure {
		configure(cfg)
	}
	if cfg.PasswordHasher == nil {
		cfg.PasswordHasher = passwordhasher.NewPBKDF2()
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	sb.config = cfg

	b.Set(cfg)
	b.Set(cfg.PasswordHasher, di.Named("security.password_hasher"), di.As[passwordhasher.Hasher]())

	hierarchy := security.NewRoleHierarchy(cfg.RoleHierarchy)
	b.Set(hierarchy)
	// Built-in voters. The voters of the application are the services
	// implementing security.Voter: they are collected with these.
	b.Set(security.NewRoleHierarchyVoter(hierarchy))
	b.Set(security.AuthenticatedVoter{})
	b.Register(func(voters []security.Voter) *security.AccessDecisionManager {
		return security.NewAccessDecisionManager(voters, security.WithStrategy(cfg.Strategy))
	})
	b.Register(security.NewAuthorizationChecker)
	b.Register(func(checker *security.AuthorizationChecker) *helper {
		return &helper{checker: checker}
	}, di.As[framework.Security]())

	b.Register(func(d *event.Dispatcher, decisions *security.AccessDecisionManager, fb *framework.FrameworkBundle, logger *slog.Logger) *FirewallListener {
		return &FirewallListener{
			config:      cfg,
			dispatcher:  d,
			decisions:   decisions,
			hasher:      cfg.PasswordHasher,
			logger:      logger,
			sessionName: fb.Config().Session.Name,
		}
	})
	return nil
}

// Boot implements framework.Booter: it resolves what depends on the built
// container — the user provider and the paths given as route names — so
// that a mistake stops the application at start-up.
func (sb *Bundle) Boot(c *di.Container) error {
	router, err := di.Get[*routing.Router](c)
	if err != nil {
		return err
	}
	fb, err := di.Get[*framework.FrameworkBundle](c)
	if err != nil {
		return err
	}
	resolve := func(firewall, option, value, def string) (string, error) {
		if value == "" {
			value = def
		}
		if strings.HasPrefix(value, "/") {
			return value, nil
		}
		path, err := router.Generate(value, nil)
		if err != nil {
			return "", fmt.Errorf("security: firewall %q: %s %q is neither a path nor a route name: %w", firewall, option, value, err)
		}
		return path, nil
	}

	for _, fw := range sb.config.firewalls {
		if fw.Disabled {
			continue
		}
		needsProvider := fw.FormLogin != nil || fw.JSONLogin != nil || fw.HTTPBasic != nil || fw.AccessToken != nil || len(fw.Authenticators) > 0
		fw.provider = fw.UserProvider
		if fw.provider == nil {
			fw.provider = sb.config.UserProvider
		}
		if fw.provider == nil && needsProvider {
			provider, err := di.Get[security.UserProvider](c)
			if err != nil {
				return fmt.Errorf("security: firewall %q has no user provider: set Config.UserProvider or register a service implementing security.UserProvider: %w", fw.name, err)
			}
			fw.provider = provider
		}
		if !fw.Stateless && !fb.Config().Session.Enabled && (fw.FormLogin != nil || fw.JSONLogin != nil) {
			return fmt.Errorf("security: firewall %q keeps the user in the session, but sessions are disabled: enable them or make the firewall Stateless", fw.name)
		}

		fw.authenticators = nil
		if form := fw.FormLogin; form != nil {
			settings := *form
			if settings.UsernameParameter == "" {
				settings.UsernameParameter = "_username"
			}
			if settings.PasswordParameter == "" {
				settings.PasswordParameter = "_password"
			}
			if settings.CSRFParameter == "" {
				settings.CSRFParameter = "_csrf_token"
			}
			if settings.CSRFTokenID == "" {
				settings.CSRFTokenID = "authenticate"
			}
			loginPath, err := resolve(fw.name, "form_login.login_path", settings.LoginPath, "/login")
			if err != nil {
				return err
			}
			checkPath, err := resolve(fw.name, "form_login.check_path", settings.CheckPath, loginPath)
			if err != nil {
				return err
			}
			target, err := resolve(fw.name, "form_login.default_target_path", settings.DefaultTargetPath, "/")
			if err != nil {
				return err
			}
			fw.authenticators = append(fw.authenticators, &formLoginAuthenticator{firewall: fw.name, config: settings, loginPath: loginPath, checkPath: checkPath, target: target})
		}
		if jsonLogin := fw.JSONLogin; jsonLogin != nil {
			settings := *jsonLogin
			if settings.UsernamePath == "" {
				settings.UsernamePath = "username"
			}
			if settings.PasswordPath == "" {
				settings.PasswordPath = "password"
			}
			checkPath, err := resolve(fw.name, "json_login.check_path", settings.CheckPath, "")
			if err != nil {
				return err
			}
			fw.authenticators = append(fw.authenticators, &jsonLoginAuthenticator{config: settings, checkPath: checkPath})
		}
		if basic := fw.HTTPBasic; basic != nil {
			realm := basic.Realm
			if realm == "" {
				realm = "Secured Area"
			}
			fw.authenticators = append(fw.authenticators, &httpBasicAuthenticator{realm: realm})
		}
		if accessToken := fw.AccessToken; accessToken != nil {
			fw.authenticators = append(fw.authenticators, &accessTokenAuthenticator{handler: accessToken.Handler, realm: accessToken.Realm})
		}
		fw.authenticators = append(fw.authenticators, fw.Authenticators...)

		if fw.Logout != nil {
			if fw.logoutPath, err = resolve(fw.name, "logout.path", fw.Logout.Path, "/logout"); err != nil {
				return err
			}
			if fw.logoutTarget, err = resolve(fw.name, "logout.target", fw.Logout.Target, "/"); err != nil {
				return err
			}
		}
	}
	return nil
}
