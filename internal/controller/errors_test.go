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

package controller

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestClassifyReconcileError(t *testing.T) {
	forbidden := fmt.Errorf("reconcile ServiceAccount ack-s3-managed: %w",
		apierrors.NewForbidden(schema.GroupResource{Resource: "serviceaccounts"}, "ack-s3-managed", errors.New("forbidden")))
	reason, msg := classifyReconcileError(forbidden, "ack-system")
	if reason != "ControllersNamespaceRBACMissing" || !strings.Contains(msg, "controllers_namespace_rbac.yaml") {
		t.Fatalf("unexpected forbidden classification: reason=%q msg=%q", reason, msg)
	}

	missingNS := fmt.Errorf("reconcile ServiceAccount ack-s3-managed: %w",
		apierrors.NewNotFound(schema.GroupResource{Resource: "namespaces"}, "ack-system"))
	reason, msg = classifyReconcileError(missingNS, "ack-system")
	if reason != "ControllersNamespaceMissing" || !strings.Contains(msg, "controllers_namespace_rbac.yaml") {
		t.Fatalf("unexpected missing namespace classification: reason=%q msg=%q", reason, msg)
	}

	generic := errors.New("transient apiserver timeout")
	reason, msg = classifyReconcileError(generic, "ack-system")
	if reason != "ReconcileFailed" || msg != generic.Error() {
		t.Fatalf("unexpected generic classification: reason=%q msg=%q", reason, msg)
	}
}
