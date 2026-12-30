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

package crds

import (
	"context"
	"fmt"
	"slices"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/cuppett/ack-service-operator/internal/lockfile"
)

// FieldOwner is the Server-Side Apply manager name for umbrella-managed CRDs.
const FieldOwner = "ack-service-operator"

// Applier applies and upgrades pinned upstream ACK CRDs via Server-Side Apply.
// It intentionally sets NO ownerReferences and NEVER deletes CRDs on disable or uninstall.
type Applier struct {
	Client   client.Client
	Lockfile *lockfile.Lockfile
}

// ApplyForService applies all shared and service-specific CRDs pinned for service.
// It returns the sorted list of CRD names applied.
func (a *Applier) ApplyForService(ctx context.Context, service string) ([]string, error) {
	files, err := a.Lockfile.AllCRDsForService(service)
	if err != nil {
		return nil, err
	}
	applied := make([]string, 0, len(files))
	for _, filename := range files {
		raw, err := lockfile.ReadCRDBytes(filename)
		if err != nil {
			return nil, fmt.Errorf("read CRD %s: %w", filename, err)
		}
		crd, err := parseCRD(raw)
		if err != nil {
			return nil, fmt.Errorf("parse CRD %s: %w", filename, err)
		}

		// Explicitly guarantee zero ownerReferences: cluster-scoped CRDs must never be
		// garbage-collected when an ACKServiceController is disabled or deleted.
		crd.SetOwnerReferences(nil)
		labels := crd.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels["ack.cuppett.dev/crd-managed-by"] = FieldOwner
		crd.SetLabels(labels)

		// Convert to unstructured for clean Server-Side Apply without zero-value struct noise.
		u, err := toUnstructured(crd)
		if err != nil {
			return nil, fmt.Errorf("convert CRD %s to unstructured: %w", crd.Name, err)
		}
		unstructured.RemoveNestedField(u.Object, "status")
		unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")

		if err := a.Client.Apply(
			ctx,
			client.ApplyConfigurationFromUnstructured(u),
			client.FieldOwner(FieldOwner),
			client.ForceOwnership,
		); err != nil {
			return nil, fmt.Errorf("server-side apply CRD %s: %w", crd.Name, err)
		}

		// Read back to confirm the CRD exists.
		var check apiextensionsv1.CustomResourceDefinition
		if err := a.Client.Get(ctx, types.NamespacedName{Name: crd.Name}, &check); err != nil {
			return nil, fmt.Errorf("verify applied CRD %s: %w", crd.Name, err)
		}
		applied = append(applied, crd.Name)
	}
	slices.Sort(applied)
	return applied, nil
}

func parseCRD(raw []byte) (*apiextensionsv1.CustomResourceDefinition, error) {
	var crd apiextensionsv1.CustomResourceDefinition
	if err := yaml.Unmarshal(raw, &crd); err != nil {
		return nil, err
	}
	if crd.Kind != "CustomResourceDefinition" || crd.Name == "" {
		return nil, fmt.Errorf("manifest is not a valid CustomResourceDefinition")
	}
	if crd.APIVersion == "" {
		crd.APIVersion = apiextensionsv1.SchemeGroupVersion.String()
	}
	return &crd, nil
}

func toUnstructured(crd *apiextensionsv1.CustomResourceDefinition) (*unstructured.Unstructured, error) {
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(crd)
	if err != nil {
		return nil, err
	}
	return &unstructured.Unstructured{Object: obj}, nil
}
