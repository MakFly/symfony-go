package packages

import (
	"github.com/MakFly/symfony-go/skeleton/app/templates"
	"github.com/MakFly/symfony-go/templatingbundle"
)

// Templating configures the TemplatingBundle.
// Symfony: config/packages/twig.yaml.
func Templating(cfg *templatingbundle.Config) {
	// Templates are read from templates/ while debugging, and from the
	// copy embedded in the binary otherwise.
	cfg.FS = templates.FS

	// Variables available in every template (Symfony: twig.globals):
	// cfg.Globals = map[string]any{"site_name": "ACME"}
}
