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

// Package hack_test checks the scripts that the workflows call.
package hack_test

import (
	"os/exec"
	"strings"
	"testing"
)

func checkTag(t *testing.T, tag string) (string, bool) {
	t.Helper()
	out, err := exec.Command("bash", "check-release-tag.sh", tag).CombinedOutput()
	if err != nil {
		if _, exited := err.(*exec.ExitError); !exited {
			t.Fatalf("run check-release-tag.sh: %v", err)
		}
	}
	return string(out), err == nil
}

func TestReleaseTagAcceptsSemVer(t *testing.T) {
	for _, tag := range []string{
		"v0.1.0", "v1.2.3", "v10.20.30", "v1.2.3-rc.1", "v1.0.0-alpha.beta.1",
		"v1.0.0-0.3.7", "v1.0.0-x-y-z.--", "v1.0.0-rc.0",
	} {
		if out, ok := checkTag(t, tag); !ok {
			t.Errorf("%q rejected: %s", tag, out)
		}
	}
}

func TestReleaseTagRejectsOtherTags(t *testing.T) {
	for _, tag := range []string{
		"", "1.2.3", "v1", "v1.2", "v1.2.3.4", "vv1.2.3", "v01.2.3", "v1.02.3", "v1.2.03",
		"v1.2.3-", "v1.2.3-01", "v1.2.3-rc..1", "v1.2.3-rc_1", "v1.2.3 ", " v1.2.3",
		"v1.2.3\nv1.2.4", "va.b.c",
	} {
		out, ok := checkTag(t, tag)
		if ok {
			t.Errorf("%q accepted", tag)
			continue
		}
		if !strings.Contains(out, "Semantic Versioning") {
			t.Errorf("%q: the message does not name the rule: %s", tag, out)
		}
	}
}

// An image tag cannot hold a "+", so a tag with build metadata would fail at
// the image push instead of here.
func TestReleaseTagRejectsBuildMetadata(t *testing.T) {
	for _, tag := range []string{"v1.2.3+build.1", "v1.2.3-rc.1+b"} {
		out, ok := checkTag(t, tag)
		if ok {
			t.Errorf("%q accepted", tag)
			continue
		}
		if !strings.Contains(out, "build metadata") {
			t.Errorf("%q: the message does not name the build metadata: %s", tag, out)
		}
	}
}
