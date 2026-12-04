package securitybundle

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/MakFly/symfony-go/di"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/httpfoundation"
	"github.com/MakFly/symfony-go/security"
)

// LoginUser logs a user in for the following requests of a test client,
// without going through the login form: it stores the user in a new session
// and returns the session cookie to give to the client.
// Symfony: KernelBrowser::loginUser().
//
//	client.SetCookie(securitybundle.LoginUser(t, kernel, user, "main"))
func LoginUser(t framework.TB, k *framework.Kernel, user security.User, firewall string) *http.Cookie {
	t.Helper()
	cookie, err := loginUser(k, user, firewall)
	if err != nil {
		t.Fatalf("securitybundle: cannot log the user in: %v", err)
	}
	return cookie
}

func loginUser(k *framework.Kernel, user security.User, firewall string) (*http.Cookie, error) {
	if user == nil {
		return nil, errors.New("the user is nil")
	}
	c := k.Container()
	cfg, err := di.Get[*Config](c)
	if err != nil {
		return nil, err
	}
	found := false
	for _, fw := range cfg.firewalls {
		if fw.name == firewall {
			if fw.Stateless || fw.Disabled {
				return nil, fmt.Errorf("the firewall %q is stateless or disabled: authenticate with a header instead", firewall)
			}
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("the firewall %q does not exist", firewall)
	}
	fb, err := di.Get[*framework.FrameworkBundle](c)
	if err != nil {
		return nil, err
	}
	handler, err := di.Get[httpfoundation.SessionHandler](c)
	if err != nil {
		return nil, fmt.Errorf("sessions are disabled: %w", err)
	}
	sessionConfig := fb.Config().Session
	session := httpfoundation.NewSession(context.Background(), handler, sessionConfig.Name, "", sessionConfig.IdleTimeout)
	session.Set(sessionUserKey(firewall), user.UserIdentifier())
	session.Set(sessionFingerprintKey(firewall), fingerprint(user))
	if _, err := session.Save(); err != nil {
		return nil, err
	}
	return &http.Cookie{Name: sessionConfig.Name, Value: session.ID(), Path: "/"}, nil
}
