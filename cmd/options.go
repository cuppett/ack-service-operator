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
	"errors"
	"fmt"
	"net/http"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

const defaultControllersNamespace = "ack-system"

type namespaceScope struct {
	OperatorNamespace    string
	ControllersNamespace string
}

// resolveNamespaceScope validates --operator-namespace and --controllers-namespace
// together and joins all errors so a misconfigured manager reports every problem at once
// without crash-looping.
func resolveNamespaceScope(operatorFlag, controllersFlag string) (namespaceScope, error) {
	var problems []error

	opNS := strings.TrimSpace(operatorFlag)
	if opNS == "" {
		problems = append(problems, fmt.Errorf(
			"operator namespace is required: pass --operator-namespace or set OPERATOR_NAMESPACE via the Downward API"))
	} else if errs := validation.IsDNS1123Label(opNS); len(errs) > 0 {
		problems = append(problems, fmt.Errorf(
			"--operator-namespace gives %q, which is not a valid namespace name: %s", opNS, strings.Join(errs, "; ")))
	}

	ctrlNS := strings.TrimSpace(controllersFlag)
	if ctrlNS == "" {
		ctrlNS = defaultControllersNamespace
	} else if errs := validation.IsDNS1123Label(ctrlNS); len(errs) > 0 {
		problems = append(problems, fmt.Errorf(
			"--controllers-namespace gives %q, which is not a valid namespace name: %s", ctrlNS, strings.Join(errs, "; ")))
	}

	if opNS != "" && ctrlNS != "" && opNS == ctrlNS {
		problems = append(problems, fmt.Errorf(
			"--controllers-namespace %q must differ from --operator-namespace %q to isolate manager and child controllers",
			ctrlNS, opNS))
	}

	if err := errors.Join(problems...); err != nil {
		return namespaceScope{}, err
	}
	return namespaceScope{
		OperatorNamespace:    opNS,
		ControllersNamespace: ctrlNS,
	}, nil
}

// namespaceConfigChecker reports a namespace configuration error to health and
// readiness probes, returning nil when the configuration is valid.
func namespaceConfigChecker(configErr error) healthz.Checker {
	return func(*http.Request) error { return configErr }
}

// addHealthChecks serves liveness at /healthz/live from a ping alone (preventing
// CrashLoopBackOff on configuration errors), while both aggregated /healthz and
// /readyz fail when configChecker reports a namespace configuration error.
func addHealthChecks(mgr ctrl.Manager, configChecker healthz.Checker) error {
	if err := mgr.AddHealthzCheck("live", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("config", configChecker); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("ping", healthz.Ping); err != nil {
		return err
	}
	return mgr.AddReadyzCheck("config", configChecker)
}
