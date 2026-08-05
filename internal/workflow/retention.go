package workflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ship/internal/manifest"
	"ship/internal/records"
	"ship/internal/version"
)

var removeVersionDirectory = os.RemoveAll

// Indirected so retention's unit tests do not need a real Git repository.
var deleteUploadRef = version.DeleteUploadRef
var maintainAppRepo = version.MaintainAppRepo

// EnforceRetention keeps the committed Version, its warm parent when the
// parent window is active, and the configured newest Version history. It is
// deliberately shared by deploy and reconcile so cleanup cannot diverge
// between the normal and recovery paths.
func EnforceRetention(root string, app records.App, box manifest.BoxConfig, current records.Deployment) error {
	currentVersion := current.Version
	protectedVersions := map[string]bool{currentVersion: true}
	warmParent := ""
	if current.Parent != "" {
		parent, err := records.LoadDeployment(root, app.ID, current.Parent)
		if err != nil {
			return fmt.Errorf("load warm parent Deployment: %w", err)
		}
		// The parent Version is history protection independent of whether its
		// execution is still warm.
		protectedVersions[parent.Version] = true
		if time.Since(current.CreatedAt.Time) < box.RetentionParentsFor {
			warmParent = parent.Version
		}
	}

	managed, err := FindManaged(app.ID)
	if err != nil {
		return fmt.Errorf("discover managed executions: %w", err)
	}
	var failures []string
	for _, item := range managed {
		versionID := item.Labels["ship.version"]
		managedLabel := item.Labels["ship.managed"] == "true" && item.Labels["ship.app"] == app.ID
		if managedLabel && (versionID == currentVersion || (warmParent != "" && versionID == warmParent)) {
			continue
		}
		name := item.ID
		if name == "" {
			name = item.Name
		}
		if name == "" {
			failures = append(failures, "managed execution has no ID")
			continue
		}
		if err := RemoveExecution(name); err != nil {
			failures = append(failures, fmt.Sprintf("remove execution %s: %v", name, err))
		}
	}

	versions, err := records.ListVersions(root, app.ID)
	if err != nil {
		return fmt.Errorf("list Versions for retention: %w", err)
	}
	keep := map[string]bool{}
	start := len(versions) - box.RetentionVersions
	if start < 0 {
		start = 0
	}
	for _, version := range versions[start:] {
		keep[version.ID] = true
	}
	for versionID := range protectedVersions {
		keep[versionID] = true
	}

	repo := version.AppRepo(root, app.ID)
	prunedRefs := false
	for _, version := range versions {
		if keep[version.ID] {
			continue
		}
		path := filepath.Join(root, "apps", app.ID, "versions", version.ID)
		if err := removeVersionDirectory(path); err != nil {
			failures = append(failures, fmt.Sprintf("prune Version %s: %v", version.ID, err))
			continue
		}
		// The Version named its upload ref, so pruning the Version releases the
		// ref. Refs with no Version yet are in-flight pushes and are left alone:
		// deleting one would break a concurrent deploy. They are transport state
		// a later explicit gc reclaims, as image bytes are.
		if version.SourceRequest == "" {
			continue
		}
		if err := deleteUploadRef(repo, version.SourceRequest); err != nil {
			failures = append(failures, fmt.Sprintf("prune upload ref for %s: %v", version.ID, err))
			continue
		}
		prunedRefs = true
	}
	if prunedRefs {
		if err := maintainAppRepo(repo); err != nil {
			failures = append(failures, fmt.Sprintf("maintain source repository: %v", err))
		}
	}
	if len(failures) != 0 {
		return fmt.Errorf("retention incomplete: %s", strings.Join(failures, "; "))
	}
	return nil
}
