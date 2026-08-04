package records

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var (
	ErrAppNotFound    = errors.New("app not found")
	ErrParentNotFound = errors.New("parent deployment not found")
)

type historyEntry struct {
	name string
	n    uint64
}

func loadHistoryApp(root, appID string) error {
	name, err := validateID(appID, "a_")
	if err != nil {
		return err
	}
	if _, err := LoadApp(root, name); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrAppNotFound, appID)
		}
		return err
	}
	return nil
}

func historyEntries(root, appID, kind, suffix string, isRecord func(os.DirEntry) bool) ([]historyEntry, error) {
	entries, err := os.ReadDir(filepath.Join(root, "apps", appID, kind))
	if os.IsNotExist(err) {
		return []historyEntry{}, nil
	}
	if err != nil {
		return nil, err
	}
	result := make([]historyEntry, 0, len(entries))
	for _, entry := range entries {
		if !isRecord(entry) {
			return nil, fmt.Errorf("invalid %s record entry %q", kind, entry.Name())
		}
		id := strings.TrimSuffix(entry.Name(), suffix)
		if kind == "versions" {
			id = entry.Name()
		}
		var prefix string
		if kind == "versions" {
			prefix = "v_"
		} else {
			prefix = "d_"
		}
		if !strings.HasPrefix(id, prefix) {
			return nil, fmt.Errorf("invalid %s record ID %q", kind, id)
		}
		n, err := strconv.ParseUint(strings.TrimPrefix(id, prefix), 10, 64)
		if err != nil || n == 0 {
			return nil, fmt.Errorf("invalid %s record ID %q", kind, id)
		}
		result = append(result, historyEntry{name: id, n: n})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].n < result[j].n })
	return result, nil
}

// ListVersions returns every strictly readable Version for an App in numeric ID order.
func ListVersions(root, appID string) ([]Version, error) {
	if err := loadHistoryApp(root, appID); err != nil {
		return nil, err
	}
	entries, err := historyEntries(root, appID, "versions", "", func(entry os.DirEntry) bool {
		return entry.IsDir()
	})
	if err != nil {
		return nil, err
	}
	versions := make([]Version, 0, len(entries))
	for _, entry := range entries {
		version, err := LoadVersion(root, appID, entry.name)
		if err != nil {
			return nil, fmt.Errorf("load Version %s: %w", entry.name, err)
		}
		versions = append(versions, version)
	}
	return versions, nil
}

// ListDeployments returns every strictly readable Deployment for an App in numeric ID order.
func ListDeployments(root, appID string) ([]Deployment, error) {
	if err := loadHistoryApp(root, appID); err != nil {
		return nil, err
	}
	entries, err := historyEntries(root, appID, "deployments", ".json", func(entry os.DirEntry) bool {
		return !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json")
	})
	if err != nil {
		return nil, err
	}
	deployments := make([]Deployment, 0, len(entries))
	for _, entry := range entries {
		deployment, err := LoadDeployment(root, appID, entry.name)
		if err != nil {
			return nil, fmt.Errorf("load Deployment %s: %w", entry.name, err)
		}
		deployments = append(deployments, deployment)
	}
	return deployments, nil
}

// ParentVersion returns the parent Deployment ID and its Version ID for the current Deployment.
func ParentVersion(root, appID string) (deploymentID, versionID string, err error) {
	if err = loadHistoryApp(root, appID); err != nil {
		return "", "", err
	}
	currentID, err := ReadCurrent(root, appID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", "", fmt.Errorf("%w: current deployment for %s", ErrParentNotFound, appID)
		}
		return "", "", err
	}
	current, err := LoadDeployment(root, appID, currentID)
	if err != nil {
		return "", "", err
	}
	if current.Parent == "" {
		return "", "", fmt.Errorf("%w: current deployment %s has no parent", ErrParentNotFound, current.ID)
	}
	parent, err := LoadDeployment(root, appID, current.Parent)
	if err != nil {
		return "", "", err
	}
	if _, err := LoadVersion(root, appID, parent.Version); err != nil {
		return "", "", err
	}
	return parent.ID, parent.Version, nil
}
