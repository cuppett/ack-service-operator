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

package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestResolveNamespaceScope(t *testing.T) {
	t.Run("defaults controllers namespace to ack-system", func(t *testing.T) {
		scope, err := resolveNamespaceScope("ack-service-operator-system", "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if scope.OperatorNamespace != "ack-service-operator-system" || scope.ControllersNamespace != "ack-system" {
			t.Fatalf("unexpected scope: %+v", scope)
		}
	})

	t.Run("rejects empty operator namespace", func(t *testing.T) {
		_, err := resolveNamespaceScope("", "ack-system")
		if err == nil || !strings.Contains(err.Error(), "operator namespace is required") {
			t.Fatalf("expected operator namespace error, got %v", err)
		}
	})

	t.Run("rejects co-located namespaces", func(t *testing.T) {
		_, err := resolveNamespaceScope("ack-system", "")
		if err == nil || !strings.Contains(err.Error(), "must differ") {
			t.Fatalf("expected distinct-namespace error, got %v", err)
		}
	})

	t.Run("rejects invalid DNS-1123 labels", func(t *testing.T) {
		_, err := resolveNamespaceScope("Bad_NS", "Also_Bad")
		if err == nil ||
			!strings.Contains(err.Error(), "operator-namespace") ||
			!strings.Contains(err.Error(), "controllers-namespace") {
			t.Fatalf("expected joined validation errors, got %v", err)
		}
	})

	t.Run("configChecker surfaces error and clears on nil", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, "/readyz", nil)
		if err := namespaceConfigChecker(nil)(req); err != nil {
			t.Fatalf("expected nil, got %v", err)
		}
		_, cfgErr := resolveNamespaceScope("ack-system", "ack-system")
		if err := namespaceConfigChecker(cfgErr)(req); err == nil {
			t.Fatal("expected config error from checker")
		}
	})
}
