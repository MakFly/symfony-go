// Package config describes the application to the kernel: its bundles, its
// services and its routes. Symfony: the config/ directory.
package config

import (
	"github.com/MakFly/symfony-go/databasebundle"
	"github.com/MakFly/symfony-go/framework"
	"github.com/MakFly/symfony-go/skeleton/app/config/packages"
	"github.com/MakFly/symfony-go/templatingbundle"
	"github.com/MakFly/symfony-go/validatorbundle"
)

// Bundles returns the bundles enabled for an environment.
// Symfony: config/bundles.php.
//
// The FrameworkBundle comes first: the other bundles build on it.
func Bundles(env string) []framework.Bundle {
	return []framework.Bundle{
		framework.NewBundle(packages.Framework),
		templatingbundle.New(packages.Templating),
		validatorbundle.New(),
		databasebundle.New(packages.Database),
	}
}
