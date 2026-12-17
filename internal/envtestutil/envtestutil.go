/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package envtestutil starts envtest's API server with the project's
// CustomResourceDefinitions. A package's tests start one in TestMain and
// share it. Only tests import it.
package envtestutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/bluedynamics/cloud-dialin/api/v1alpha1"
)

// Options says what Start installs besides the CRDs.
type Options struct {
	// WebhookPaths are the files or directories, relative to the repository
	// root, of the webhook configurations to install. Empty installs none.
	WebhookPaths []string
}

// Env is a running API server with the CRDs installed. The embedded
// Environment holds its rest.Config, its webhook serving options and Stop.
type Env struct {
	*envtest.Environment
	// Scheme has client-go's types and the dialin types.
	Scheme *runtime.Scheme
	// Client talks to the API server through Scheme.
	Client client.Client
}

// Start starts the API server with the CRDs of config/crd/bases and the
// webhooks opts names. The caller stops it with Env.Stop.
func Start(opts Options) (*Env, error) {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	root := repoRoot()
	env := &envtest.Environment{
		Scheme:                scheme,
		CRDDirectoryPaths:     []string{filepath.Join(root, "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	for _, p := range opts.WebhookPaths {
		env.WebhookInstallOptions.Paths = append(env.WebhookInstallOptions.Paths, filepath.Join(root, p))
	}
	return start(env)
}

// start starts env and connects a client through env.Scheme. When either
// fails, it stops env: envtest fails a CRD or webhook install after etcd and
// the API server run, and leaves them running.
func start(env *envtest.Environment) (*Env, error) {
	cfg, err := env.Start()
	if err != nil {
		err = stopAfter(env, fmt.Errorf("start envtest: %w", err))
		if os.Getenv("KUBEBUILDER_ASSETS") == "" {
			return nil, fmt.Errorf("%w; make test sets KUBEBUILDER_ASSETS, "+
				"by hand run KUBEBUILDER_ASSETS=$(make -s envtest-assets) go test", err)
		}
		return nil, err
	}
	c, err := client.New(cfg, client.Options{Scheme: env.Scheme})
	if err != nil {
		return nil, stopAfter(env, fmt.Errorf("envtest client: %w", err))
	}
	return &Env{Environment: env, Scheme: env.Scheme, Client: c}, nil
}

// stopAfter stops env, which may be partly started, and returns err joined
// with the stop's error, if any.
func stopAfter(env *envtest.Environment, err error) error {
	if stopErr := env.Stop(); stopErr != nil {
		return errors.Join(err, fmt.Errorf("stop envtest: %w", stopErr))
	}
	return err
}

// repoRoot is the repository root, found from this file's path, so that a
// package's tests find config/ whatever their working directory.
func repoRoot() string {
	_, file, _, _ := goruntime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..")
}
