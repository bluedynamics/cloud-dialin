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

package envtestutil

import (
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestStartStopsTheControlPlaneWhenItFails starts an environment whose CRD
// the API server refuses. envtest fails after etcd and the API server run;
// start must stop both, or a failed TestMain leaves them behind.
func TestStartStopsTheControlPlaneWhenItFails(t *testing.T) {
	env := &envtest.Environment{
		Scheme:                runtime.NewScheme(),
		CRDDirectoryPaths:     []string{filepath.Join("testdata", "refused")},
		ErrorIfCRDPathMissing: true,
	}
	t.Cleanup(func() { _ = env.Stop() }) // only matters when start leaves them running

	got, err := start(env)
	require.ErrorContains(t, err, "unable to install CRDs onto control plane")
	assert.Nil(t, got)

	for name, addr := range map[string]string{
		"kube-apiserver": env.ControlPlane.APIServer.HostPort(),
		"etcd":           env.ControlPlane.Etcd.URL.Host,
	} {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			_ = conn.Close()
		}
		assert.Error(t, err, "%s still accepts connections on %s", name, addr)
	}
}
