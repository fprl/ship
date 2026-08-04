package workflow

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ship/internal/manifest"
	"ship/internal/records"
	"ship/internal/runtime"
)

// PodmanRun is the workflow's injectable image-management boundary. Container
// lifecycle and observation remain owned by runtime; retention only needs the
// existing Podman command seam for image removal.
var PodmanRun = func(ctx context.Context, args ...string) ([]byte, error) {
	return runtime.PodmanRun(ctx, args...)
}

var RemoveImage = func(digest string) error {
	digest, err := runtime.NormalizeImageDigest(digest)
	if err != nil {
		return err
	}
	if _, err := PodmanRun(context.Background(), "rmi", digest); err != nil {
		return fmt.Errorf("podman rmi: %w", err)
	}
	return nil
}

var removeVersionDirectory = os.RemoveAll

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

	removedDigests := map[string]bool{}
	for _, version := range versions {
		if keep[version.ID] {
			continue
		}
		path := filepath.Join(root, "apps", app.ID, "versions", version.ID)
		if err := removeVersionDirectory(path); err != nil {
			failures = append(failures, fmt.Sprintf("prune Version %s: %v", version.ID, err))
			continue
		}
		digest, normalizeErr := runtime.NormalizeImageDigest(version.ImageDigest)
		if normalizeErr != nil {
			failures = append(failures, fmt.Sprintf("pruned Version %s has invalid image: %v", version.ID, normalizeErr))
			continue
		}
		removedDigests[digest] = true
	}

	retainedDigests := map[string]bool{}
	for _, version := range versions {
		if keep[version.ID] {
			digest, normalizeErr := runtime.NormalizeImageDigest(version.ImageDigest)
			if normalizeErr != nil {
				failures = append(failures, fmt.Sprintf("retained Version %s has invalid image: %v", version.ID, normalizeErr))
				continue
			}
			retainedDigests[digest] = true
		}
	}
	if len(removedDigests) != 0 {
		imageOutput, err := PodmanRun(context.Background(), "images", "-q", "--no-trunc")
		if err != nil {
			failures = append(failures, fmt.Sprintf("list images: %v", err))
		} else {
			for _, line := range strings.Split(string(imageOutput), "\n") {
				imageID := strings.TrimSpace(line)
				if imageID == "" {
					continue
				}
				digest, normalizeErr := runtime.NormalizeImageDigest(imageID)
				if normalizeErr != nil {
					failures = append(failures, fmt.Sprintf("podman image listing has invalid image %q: %v", imageID, normalizeErr))
					continue
				}
				if !removedDigests[digest] || retainedDigests[digest] {
					continue
				}
				if err := RemoveImage(digest); err != nil {
					if isImageInUseError(err) {
						log.Printf("ship retention: image remains in use App=%s digest=%s: %v", app.ID, digest, err)
						continue
					}
					failures = append(failures, fmt.Sprintf("remove image %s: %v", digest, err))
				}
			}
		}
	}
	if len(failures) != 0 {
		return fmt.Errorf("retention incomplete: %s", strings.Join(failures, "; "))
	}
	return nil
}

func isImageInUseError(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "in use") || strings.Contains(message, "being used") || strings.Contains(message, "used by")
}
