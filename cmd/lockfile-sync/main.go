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

// Command lockfile-sync ingests all ack-*-controller packages from
// redhat-openshift-ecosystem/community-operators-prod, resolves every upstream
// ACK controller image to an immutable multi-arch sha256 digest, copies and
// validates every service CRD, and writes internal/lockfile/lockfile.yaml.
package main

import (
	"bytes"
	"cmp"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"

	"github.com/cuppett/ack-service-operator/internal/lockfile"
)

const defaultCatalogRepo = "https://github.com/redhat-openshift-ecosystem/community-operators-prod.git"

var semverRe = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

type semver struct {
	raw        string
	major      int
	minor      int
	patch      int
	prerelease string
}

func parseSemver(s string) (semver, bool) {
	m := semverRe.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	return semver{raw: s, major: maj, minor: min, patch: pat, prerelease: m[4]}, true
}

func compareSemver(a, b semver) int {
	if a.major != b.major {
		return cmpInt(a.major, b.major)
	}
	if a.minor != b.minor {
		return cmpInt(a.minor, b.minor)
	}
	if a.patch != b.patch {
		return cmpInt(a.patch, b.patch)
	}
	// Release > prerelease.
	if a.prerelease == "" && b.prerelease != "" {
		return 1
	}
	if a.prerelease != "" && b.prerelease == "" {
		return -1
	}
	return strings.Compare(a.prerelease, b.prerelease)
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

type csvDoc struct {
	Kind string `json:"kind"`
	Spec struct {
		Version string `json:"version"`
		Install struct {
			Spec struct {
				Permissions []struct {
					ServiceAccountName string              `json:"serviceAccountName"`
					Rules              []rbacv1.PolicyRule `json:"rules"`
				} `json:"permissions"`
				ClusterPermissions []struct {
					ServiceAccountName string              `json:"serviceAccountName"`
					Rules              []rbacv1.PolicyRule `json:"rules"`
				} `json:"clusterPermissions"`
				Deployments []struct {
					Name string                `json:"name"`
					Spec appsv1.DeploymentSpec `json:"spec"`
				} `json:"deployments"`
			} `json:"spec"`
		} `json:"install"`
	} `json:"spec"`
}

type serviceParseResult struct {
	service  string
	entry    lockfile.ServiceEntry
	crdFiles map[string][]byte // filename -> raw YAML
	err      error
}

func main() {
	var (
		repoURL      string
		sourceDir    string
		outDir       string
		rbacOutFile  string
		fromLockfile bool
		workers      int
		skipDigest   bool
	)
	flag.StringVar(&repoURL, "repo", defaultCatalogRepo, "Git repository URL for community-operators-prod")
	flag.StringVar(&sourceDir, "source-dir", "", "Optional local checkout of community-operators-prod (skips git clone)")
	flag.StringVar(&outDir, "out-dir", "internal/lockfile",
		"Output directory containing lockfile.yaml and crds/")
	flag.StringVar(&rbacOutFile, "rbac-out", "internal/controller/zz_generated_lockfile_rbac.go",
		"Generated Go file holding kubebuilder RBAC markers for delegated service rules")
	flag.BoolVar(&fromLockfile, "from-lockfile", false,
		"Regenerate RBAC markers from existing out-dir/lockfile.yaml without syncing upstream")
	flag.IntVar(&workers, "workers", 12, "Concurrent digest inspection workers")
	flag.BoolVar(&skipDigest, "skip-digest-resolve", false, "Skip skopeo digest resolution (for offline testing only)")
	flag.Parse()

	if fromLockfile {
		runFromLockfile(outDir, rbacOutFile)
		return
	}

	syncUpstreamCatalog(repoURL, sourceDir, outDir, rbacOutFile, workers, skipDigest)
}

func runFromLockfile(outDir, rbacOutFile string) {
	raw, err := os.ReadFile(filepath.Join(outDir, "lockfile.yaml"))
	if err != nil {
		fatalf("read lockfile.yaml: %v", err)
	}
	var lf lockfile.Lockfile
	if err := yaml.Unmarshal(raw, &lf); err != nil {
		fatalf("parse lockfile.yaml: %v", err)
	}
	if err := writeDelegatedRBACMarkers(rbacOutFile, &lf); err != nil {
		fatalf("write delegated RBAC markers: %v", err)
	}
	fmt.Printf("Wrote %s from existing lockfile (%d services)\n", rbacOutFile, len(lf.Services))
}

func syncUpstreamCatalog(repoURL, sourceDir, outDir, rbacOutFile string, workers int, skipDigest bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	if sourceDir == "" {
		tmpDir, err := os.MkdirTemp("", "ack-lockfile-sync-*")
		if err != nil {
			fatalf("create temp dir: %v", err)
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		sourceDir = filepath.Join(tmpDir, "community-operators-prod")
		fmt.Printf("Sparse-cloning %s ...\n", repoURL)
		if err := sparseClone(ctx, repoURL, sourceDir); err != nil {
			fatalf("sparse clone: %v", err)
		}
	}

	commitSHA := gitHeadSHA(ctx, sourceDir)
	operatorsDir := filepath.Join(sourceDir, "operators")
	pkgs := discoverACKPackages(operatorsDir)
	fmt.Printf("Found %d ACK packages in community-operators-prod (commit %s)\n", len(pkgs), shortSHA(commitSHA))

	sharedCRDs := []string{
		"services.k8s.aws_fieldexports.yaml",
		"services.k8s.aws_iamroleselectors.yaml",
	}
	sharedNames := map[string]bool{
		"fieldexports.services.k8s.aws":     true,
		"iamroleselectors.services.k8s.aws": true,
	}

	crdsDir := filepath.Join(outDir, "crds")
	ensureSharedCRDs(crdsDir, sharedCRDs)

	results := processAllPackages(ctx, operatorsDir, pkgs, sharedNames, workers, skipDigest)
	lf, keepFiles, totalCRDs := writeSyncedCRDs(results, crdsDir, commitSHA, sharedCRDs, len(pkgs))
	pruneStaleCRDs(crdsDir, keepFiles)

	outBytes, err := yaml.Marshal(lf)
	if err != nil {
		fatalf("marshal lockfile: %v", err)
	}
	outPath := filepath.Join(outDir, "lockfile.yaml")
	if err := os.WriteFile(outPath, outBytes, 0o644); err != nil {
		fatalf("write %s: %v", outPath, err)
	}
	if err := writeDelegatedRBACMarkers(rbacOutFile, &lf); err != nil {
		fatalf("write delegated RBAC markers: %v", err)
	}

	fmt.Printf("Wrote %s (%d services, %d service CRDs + %d shared CRDs) and %s\n",
		outPath, len(lf.Services), totalCRDs, len(sharedCRDs), rbacOutFile)
}

func discoverACKPackages(operatorsDir string) []string {
	entries, err := os.ReadDir(operatorsDir)
	if err != nil {
		fatalf("read operators dir %s: %v", operatorsDir, err)
	}
	var pkgs []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, "ack-") && strings.HasSuffix(name, "-controller") {
			pkgs = append(pkgs, name)
		}
	}
	slices.Sort(pkgs)
	if len(pkgs) == 0 {
		fatalf("no ack-*-controller packages found in %s", operatorsDir)
	}
	return pkgs
}

func ensureSharedCRDs(crdsDir string, sharedCRDs []string) {
	if err := os.MkdirAll(crdsDir, 0o755); err != nil {
		fatalf("mkdir %s: %v", crdsDir, err)
	}
	for _, sc := range sharedCRDs {
		if _, err := os.Stat(filepath.Join(crdsDir, sc)); err != nil {
			fatalf("missing required shared CRD %s: %v", filepath.Join(crdsDir, sc), err)
		}
	}
}

func processAllPackages(
	ctx context.Context,
	operatorsDir string,
	pkgs []string,
	sharedNames map[string]bool,
	workers int,
	skipDigest bool,
) []serviceParseResult {
	results := make([]serviceParseResult, len(pkgs))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i, pkg := range pkgs {
		wg.Add(1)
		go func(idx int, pkgName string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[idx] = processPackage(ctx, operatorsDir, pkgName, sharedNames, skipDigest)
		}(i, pkg)
	}
	wg.Wait()
	return results
}

func writeSyncedCRDs(
	results []serviceParseResult,
	crdsDir, commitSHA string,
	sharedCRDs []string,
	svcCap int,
) (lockfile.Lockfile, map[string]bool, int) {
	lf := lockfile.Lockfile{
		SchemaVersion: "v1",
		SourceCommit:  commitSHA,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
		Cadence:       "weekly-with-cve-fast-track",
		SharedCRDs:    sharedCRDs,
		Services:      make(map[string]lockfile.ServiceEntry, svcCap),
	}
	keepFiles := make(map[string]bool, len(sharedCRDs))
	for _, sc := range sharedCRDs {
		keepFiles[sc] = true
	}
	var errs []string
	totalCRDs := 0
	for _, res := range results {
		if res.err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", res.service, res.err))
			continue
		}
		lf.Services[res.service] = res.entry
		for fname, raw := range res.crdFiles {
			keepFiles[fname] = true
			if err := os.WriteFile(filepath.Join(crdsDir, fname), raw, 0o644); err != nil {
				errs = append(errs, fmt.Sprintf("write %s: %v", fname, err))
			}
			totalCRDs++
		}
	}
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintf(os.Stderr, "ERROR: %s\n", e)
		}
		os.Exit(1)
	}
	return lf, keepFiles, totalCRDs
}

func pruneStaleCRDs(crdsDir string, keepFiles map[string]bool) {
	existingCRDs, err := os.ReadDir(crdsDir)
	if err != nil {
		fatalf("read %s: %v", crdsDir, err)
	}
	for _, e := range existingCRDs {
		if !e.IsDir() && !keepFiles[e.Name()] {
			if err := os.Remove(filepath.Join(crdsDir, e.Name())); err != nil {
				fatalf("remove stale CRD %s: %v", e.Name(), err)
			}
		}
	}
}

// writeDelegatedRBACMarkers emits a generated Go file containing // +kubebuilder:rbac
// markers covering the exact deduplicated union of all service ClusterRules in lf.
// NamespaceRules (leases/events) are granted strictly via config/rbac/controllers_namespace_rbac.yaml
// in ack-system, never in ClusterRole. Holding this explicit subset allows Kubernetes RBAC
// delegation without bind or escalate.
func writeDelegatedRBACMarkers(outFile string, lf *lockfile.Lockfile) error {
	// group -> resource -> set of verbs (ClusterRules only)
	perms := make(map[string]map[string]map[string]struct{})
	validateRules := func(rules []rbacv1.PolicyRule, record bool) error {
		for _, r := range rules {
			for _, g := range r.APIGroups {
				if g == "*" {
					return fmt.Errorf("wildcard apiGroup is forbidden in delegated ACK RBAC")
				}
				if record && perms[g] == nil {
					perms[g] = make(map[string]map[string]struct{})
				}
				for _, res := range r.Resources {
					if res == "*" {
						return fmt.Errorf("wildcard resource is forbidden in delegated ACK RBAC (group=%q)", g)
					}
					if record && perms[g][res] == nil {
						perms[g][res] = make(map[string]struct{})
					}
					for _, v := range r.Verbs {
						if v == "*" || v == "bind" || v == "escalate" {
							return fmt.Errorf("forbidden verb %q in delegated ACK RBAC (group=%q resource=%q)", v, g, res)
						}
						if record {
							perms[g][res][v] = struct{}{}
						}
					}
				}
			}
		}
		return nil
	}

	svcNames := make([]string, 0, len(lf.Services))
	for name := range lf.Services {
		svcNames = append(svcNames, name)
	}
	slices.Sort(svcNames)
	for _, name := range svcNames {
		entry := lf.Services[name]
		if err := validateRules(entry.NamespaceRules, false); err != nil {
			return fmt.Errorf("service %s namespaceRules: %w", name, err)
		}
		if err := validateRules(entry.ClusterRules, true); err != nil {
			return fmt.Errorf("service %s clusterRules: %w", name, err)
		}
	}

	type gvKey struct {
		group string
		verbs string
	}
	grouped := make(map[gvKey][]string)
	for g, resMap := range perms {
		for res, vSet := range resMap {
			verbs := make([]string, 0, len(vSet))
			for v := range vSet {
				verbs = append(verbs, v)
			}
			slices.Sort(verbs)
			key := gvKey{group: g, verbs: strings.Join(verbs, ";")}
			grouped[key] = append(grouped[key], res)
		}
	}

	keys := make([]gvKey, 0, len(grouped))
	for k := range grouped {
		slices.Sort(grouped[k])
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b gvKey) int {
		if c := cmp.Compare(a.group, b.group); c != 0 {
			return c
		}
		return cmp.Compare(a.verbs, b.verbs)
	})

	var buf bytes.Buffer
	buf.WriteString("// Code generated by cmd/lockfile-sync; DO NOT EDIT.\n")
	buf.WriteString("// Delegated ClusterRole RBAC union for all ACK service controllers\n")
	buf.WriteString("// pinned in internal/lockfile/lockfile.yaml.\n")
	buf.WriteString("// Holding this explicit subset allows Kubernetes RBAC delegation without bind or escalate.\n\n")
	buf.WriteString("package controller\n\n")
	for _, k := range keys {
		grp := k.group
		if grp == "" {
			grp = `""`
		}
		fmt.Fprintf(&buf, "// +kubebuilder:rbac:groups=%s,resources=%s,verbs=%s\n",
			grp, strings.Join(grouped[k], ";"), k.verbs)
	}
	return os.WriteFile(outFile, buf.Bytes(), 0o644)
}

func processPackage(
	ctx context.Context,
	operatorsDir, pkgName string,
	sharedCRDNames map[string]bool,
	skipDigest bool,
) serviceParseResult {
	svc := strings.TrimSuffix(strings.TrimPrefix(pkgName, "ack-"), "-controller")
	pkgDir := filepath.Join(operatorsDir, pkgName)

	verEntries, err := os.ReadDir(pkgDir)
	if err != nil {
		return serviceParseResult{service: svc, err: err}
	}
	var best semver
	found := false
	for _, e := range verEntries {
		if !e.IsDir() {
			continue
		}
		sv, ok := parseSemver(e.Name())
		if !ok {
			continue
		}
		if !found || compareSemver(sv, best) > 0 {
			best = sv
			found = true
		}
	}
	if !found {
		return serviceParseResult{service: svc, err: fmt.Errorf("no semver version dirs in %s", pkgDir)}
	}

	manifestsDir := filepath.Join(pkgDir, best.raw, "manifests")
	mEntries, err := os.ReadDir(manifestsDir)
	if err != nil {
		return serviceParseResult{service: svc, err: fmt.Errorf("read manifests dir: %w", err)}
	}

	var csv *csvDoc
	crdFiles := make(map[string][]byte)
	var crdNames []string

	for _, e := range mEntries {
		if e.IsDir() || (!strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml")) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(manifestsDir, e.Name()))
		if err != nil {
			return serviceParseResult{service: svc, err: err}
		}
		var meta struct {
			Kind string `json:"kind"`
		}
		if err := yaml.Unmarshal(raw, &meta); err != nil {
			return serviceParseResult{service: svc, err: fmt.Errorf("parse %s: %w", e.Name(), err)}
		}
		switch meta.Kind {
		case "ClusterServiceVersion":
			var parsed csvDoc
			if err := yaml.Unmarshal(raw, &parsed); err != nil {
				return serviceParseResult{service: svc, err: fmt.Errorf("parse CSV %s: %w", e.Name(), err)}
			}
			csv = &parsed
		case "CustomResourceDefinition":
			var crd apiextensionsv1.CustomResourceDefinition
			if err := yaml.Unmarshal(raw, &crd); err != nil {
				return serviceParseResult{service: svc, err: fmt.Errorf("parse CRD %s: %w", e.Name(), err)}
			}
			if crd.Name == "" {
				return serviceParseResult{service: svc, err: fmt.Errorf("CRD %s has empty metadata.name", e.Name())}
			}
			if sharedCRDNames[crd.Name] {
				continue
			}
			fname := fmt.Sprintf("%s.yaml", crd.Name)
			crdFiles[fname] = raw
			crdNames = append(crdNames, fname)
		}
	}
	if csv == nil {
		return serviceParseResult{service: svc, err: fmt.Errorf("no ClusterServiceVersion found in %s", manifestsDir)}
	}
	deploys := csv.Spec.Install.Spec.Deployments
	if len(deploys) == 0 || len(deploys[0].Spec.Template.Spec.Containers) == 0 {
		return serviceParseResult{service: svc, err: fmt.Errorf("CSV has no controller container")}
	}
	imageRef := deploys[0].Spec.Template.Spec.Containers[0].Image
	if !skipDigest {
		pinned, err := resolveImageDigest(ctx, imageRef)
		if err != nil {
			return serviceParseResult{service: svc, err: fmt.Errorf("resolve image %s: %w", imageRef, err)}
		}
		imageRef = pinned
	}

	var nsRules []rbacv1.PolicyRule
	for _, p := range csv.Spec.Install.Spec.Permissions {
		nsRules = append(nsRules, p.Rules...)
	}
	var clusterRules []rbacv1.PolicyRule
	for _, cp := range csv.Spec.Install.Spec.ClusterPermissions {
		clusterRules = append(clusterRules, cp.Rules...)
	}
	if len(clusterRules) == 0 {
		return serviceParseResult{service: svc, err: fmt.Errorf("CSV defines no clusterPermissions")}
	}
	if len(crdNames) == 0 {
		return serviceParseResult{service: svc, err: fmt.Errorf("bundle defines no service CRDs")}
	}
	slices.Sort(crdNames)

	return serviceParseResult{
		service: svc,
		entry: lockfile.ServiceEntry{
			Version:        best.raw,
			Image:          imageRef,
			Chart:          fmt.Sprintf("oci://public.ecr.aws/aws-controllers-k8s/%s-chart", svc),
			LegacyPackage:  pkgName,
			CRDs:           crdNames,
			NamespaceRules: nsRules,
			ClusterRules:   clusterRules,
		},
		crdFiles: crdFiles,
	}
}

func resolveImageDigest(ctx context.Context, imageRef string) (string, error) {
	if strings.Contains(imageRef, "@sha256:") {
		return imageRef, nil
	}
	repo := imageRef
	if idx := strings.LastIndex(imageRef, ":"); idx > strings.LastIndex(imageRef, "/") {
		repo = imageRef[:idx]
	}

	var lastErr error
	for attempt := range 3 {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * time.Second)
		}
		cmd := exec.CommandContext(ctx, "skopeo", "inspect", "--format", "{{.Digest}}", "docker://"+imageRef)
		var out, errBuf bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errBuf
		if err := cmd.Run(); err != nil {
			lastErr = fmt.Errorf("%w: %s", err, strings.TrimSpace(errBuf.String()))
			continue
		}
		digest := strings.TrimSpace(out.String())
		if !strings.HasPrefix(digest, "sha256:") {
			lastErr = fmt.Errorf("unexpected skopeo digest %q", digest)
			continue
		}
		return repo + "@" + digest, nil
	}
	return "", lastErr
}

func sparseClone(ctx context.Context, repoURL, dest string) error {
	run := func(dir string, args ...string) error {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		var errBuf bytes.Buffer
		cmd.Stderr = &errBuf
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git %v: %w: %s", args, err, strings.TrimSpace(errBuf.String()))
		}
		return nil
	}
	if err := run("", "clone", "--depth=1", "--filter=blob:none", "--sparse", repoURL, dest); err != nil {
		return err
	}
	return run(dest, "sparse-checkout", "set", "--no-cone", "/operators/ack-*-controller/")
}

func gitHeadSHA(ctx context.Context, dir string) string {
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
