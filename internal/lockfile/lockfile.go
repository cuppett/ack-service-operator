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
	"embed"
	"fmt"
	"path"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

//go:embed lockfile.yaml crds/*.yaml
var embeddedFS embed.FS

// Lockfile pins the exact upstream ACK controller versions, image digests,
// CRD manifests, and RBAC rules supported by this release of the umbrella operator.
type Lockfile struct {
	SchemaVersion string                  `json:"schemaVersion"`
	SourceCommit  string                  `json:"sourceCommit,omitempty"`
	UpdatedAt     string                  `json:"updatedAt"`
	Cadence       string                  `json:"cadence"`
	SharedCRDs    []string                `json:"sharedCRDs"`
	Services      map[string]ServiceEntry `json:"services"`
}

// ServiceEntry defines one pinned upstream ACK service controller.
type ServiceEntry struct {
	Version        string              `json:"version"`
	Image          string              `json:"image"`
	Chart          string              `json:"chart"`
	LegacyPackage  string              `json:"legacyPackage"`
	CRDs           []string            `json:"crds"`
	NamespaceRules []rbacv1.PolicyRule `json:"namespaceRules"`
	ClusterRules   []rbacv1.PolicyRule `json:"clusterRules"`
}

// Load parses and validates the embedded lockfile.
func Load() (*Lockfile, error) {
	raw, err := embeddedFS.ReadFile("lockfile.yaml")
	if err != nil {
		return nil, fmt.Errorf("read embedded lockfile: %w", err)
	}
	var lf Lockfile
	if err := yaml.Unmarshal(raw, &lf); err != nil {
		return nil, fmt.Errorf("parse embedded lockfile: %w", err)
	}
	if err := lf.Validate(); err != nil {
		return nil, err
	}
	return &lf, nil
}

// Validate checks structural invariants across the lockfile and embedded CRDs.
func (l *Lockfile) Validate() error {
	if l.SchemaVersion != "v1" {
		return fmt.Errorf("unsupported lockfile schemaVersion %q", l.SchemaVersion)
	}
	if len(l.Services) == 0 {
		return fmt.Errorf("lockfile defines no services")
	}
	for _, f := range l.SharedCRDs {
		if _, err := ReadCRDBytes(f); err != nil {
			return fmt.Errorf("shared CRD %q: %w", f, err)
		}
	}
	for name, entry := range l.Services {
		if entry.Version == "" {
			return fmt.Errorf("service %q: empty version", name)
		}
		if !strings.Contains(entry.Image, "@sha256:") {
			return fmt.Errorf("service %q: image %q must be pinned by sha256 digest", name, entry.Image)
		}
		if entry.LegacyPackage == "" {
			return fmt.Errorf("service %q: empty legacyPackage", name)
		}
		if len(entry.CRDs) == 0 {
			return fmt.Errorf("service %q: no CRDs listed", name)
		}
		for _, f := range entry.CRDs {
			if _, err := ReadCRDBytes(f); err != nil {
				return fmt.Errorf("service %q CRD %q: %w", name, f, err)
			}
		}
		if len(entry.ClusterRules) == 0 {
			return fmt.Errorf("service %q: no clusterRules defined", name)
		}
	}
	return nil
}

// Lookup returns the pinned entry for a service name.
func (l *Lockfile) Lookup(service string) (ServiceEntry, bool) {
	entry, ok := l.Services[service]
	return entry, ok
}

// SupportedServices returns the sorted list of service identifiers in the lockfile.
func (l *Lockfile) SupportedServices() []string {
	names := make([]string, 0, len(l.Services))
	for name := range l.Services {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// AllCRDsForService returns the deduplicated, ordered list of shared + service CRD filenames.
func (l *Lockfile) AllCRDsForService(service string) ([]string, error) {
	entry, ok := l.Services[service]
	if !ok {
		return nil, fmt.Errorf("service %q is not in lockfile", service)
	}
	seen := make(map[string]struct{}, len(l.SharedCRDs)+len(entry.CRDs))
	out := make([]string, 0, len(l.SharedCRDs)+len(entry.CRDs))
	for _, f := range append(append([]string{}, l.SharedCRDs...), entry.CRDs...) {
		if _, dup := seen[f]; dup {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out, nil
}

// ReadCRDBytes returns the raw YAML bytes of an embedded CRD manifest.
func ReadCRDBytes(filename string) ([]byte, error) {
	clean := path.Clean(filename)
	if strings.Contains(clean, "/") || strings.HasPrefix(clean, ".") {
		return nil, fmt.Errorf("invalid CRD filename %q", filename)
	}
	return embeddedFS.ReadFile(path.Join("crds", clean))
}
