package mongodb_test

import (
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"

	"github.com/reusserdesign/laravel-go-mongodb"
	"github.com/reusserdesign/laravel-go-mongodb/mongodbtest"
)

// newApp returns a test application with the package installed, on
// memory or on LARAVEL_GO_MONGODB_TEST_URI's server.
func newApp(t *testing.T, configure func(cfg *mongodb.Config), with ...laraveltest.Option) *laraveltest.Client {
	t.Helper()
	changes := []func(cfg *mongodb.Config){mongodbtest.Database(t)}
	if configure != nil {
		changes = append([]func(cfg *mongodb.Config){configure}, changes...)
	}

	return laraveltest.New(t, laravel.Options{
		Packages: []laravel.Package{mongodb.New(changes...)},
	}, with...)
}
