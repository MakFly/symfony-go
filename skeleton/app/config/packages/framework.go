// Package packages holds the configuration of each bundle.
// Symfony: config/packages/*.yaml.
package packages

import (
	"os"

	"github.com/MakFly/symfony-go/framework"
)

// Framework configures the FrameworkBundle. cfg arrives filled with the
// defaults. Symfony: config/packages/framework.yaml.
func Framework(cfg *framework.Config) {
	cfg.Secret = os.Getenv("APP_SECRET")

	// Behind a reverse proxy or a load balancer, declare it so that the
	// client IP and the HTTPS scheme are read from its headers:
	// cfg.TrustedProxies = []string{"private_ranges"}

	// Environment-specific configuration (Symfony: when@prod):
	// if os.Getenv("APP_ENV") == "prod" {
	// 	cfg.Session.CookieSecure = framework.CookieSecureAlways
	// }
}
