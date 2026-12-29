/*
Copyright 2026 Stephen Cuppett.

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

package lockfile

import (
	"slices"
	"strings"
	"testing"
)

func TestLoadEmbeddedLockfile(t *testing.T) {
	lf, err := Load()
	if err != nil {
		t.Fatalf("Load() failed: %v", err)
	}
	got := lf.SupportedServices()
	if !slices.Equal(got, []string{"s3", "sqs"}) {
		t.Fatalf("unexpected services: got %v, want [s3 sqs]", got)
	}

	for _, svc := range got {
		entry, ok := lf.Lookup(svc)
		if !ok {
			t.Fatalf("Lookup(%q) returned false", svc)
		}
		if !strings.Contains(entry.Image, "@sha256:") {
			t.Errorf("service %q image not digest-pinned: %s", svc, entry.Image)
		}
		crds, err := lf.AllCRDsForService(svc)
		if err != nil {
			t.Fatalf("AllCRDsForService(%q): %v", svc, err)
		}
		if len(crds) < 3 {
			t.Errorf("service %q expected shared + service CRDs, got %v", svc, crds)
		}
	}
}

func TestReadCRDBytesRejectsTraversal(t *testing.T) {
	for _, bad := range []string{"../lockfile.yaml", "/etc/passwd", "sub/file.yaml"} {
		if _, err := ReadCRDBytes(bad); err == nil {
			t.Errorf("expected error for invalid CRD filename %q", bad)
		}
	}
}
