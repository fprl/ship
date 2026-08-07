package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
	"ship/internal/records"
)

var (
	ErrResourceAlreadyGranted = errors.New("Resource already grants App")
	ErrResourceNotGranted     = errors.New("Resource does not grant App")
	ErrResourceHasGrants      = errors.New("Resource still has App grants")
	ErrResourceInUse          = errors.New("Resource is projected by running containers")
)

type appNotFoundError struct{ err error }

func (e appNotFoundError) Error() string { return e.err.Error() }

func (e appNotFoundError) Unwrap() error { return e.err }

func (e appNotFoundError) Is(target error) bool {
	return target == records.ErrAppNotFound || errors.Is(e.err, target)
}

// ResourceGrantsActiveError names the grants that prevent a human from
// removing a Resource. The bytes stay intact until every App grant is
// explicitly revoked.
type ResourceGrantsActiveError struct {
	Resource string
	Grants   []string
}

func (e *ResourceGrantsActiveError) Error() string {
	return fmt.Sprintf("resource remove refused: Resource %q still grants App(s) %s", e.Resource, strings.Join(e.Grants, ", "))
}

func (e *ResourceGrantsActiveError) Unwrap() error { return ErrResourceHasGrants }

// ResourceRunningContainersError names live managed containers whose
// observed App/Version labels resolve to a binding of this Resource.
type ResourceRunningContainersError struct {
	Resource   string
	Containers []string
}

func (e *ResourceRunningContainersError) Error() string {
	return fmt.Sprintf("resource remove refused: Resource %q is projected by running container(s) %s", e.Resource, strings.Join(e.Containers, ", "))
}

func (e *ResourceRunningContainersError) Unwrap() error { return ErrResourceInUse }

func withResourceLock(root, name string, fn func() error) error {
	id := records.ResourceID(name)
	if id == "" {
		return fmt.Errorf("%w %q", records.ErrInvalidResourceName, name)
	}
	lockDir := filepath.Join(root, "locks")
	if err := os.MkdirAll(lockDir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(lockDir, "resource-"+id), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	defer unix.Flock(int(f.Fd()), unix.LOCK_UN)
	return fn()
}

// withVersionResourceLocks acquires every Resource bound by a Version once,
// in the §9 sorted-name order. Callers hold the App lock before entering this
// helper; the callback is kept to the narrow create/start window.
func withVersionResourceLocks(root string, v records.Version, fn func() error) error {
	names := make([]string, 0, len(v.Bindings))
	seen := make(map[string]struct{}, len(v.Bindings))
	for _, binding := range v.Bindings {
		if _, ok := seen[binding.Resource]; ok {
			continue
		}
		seen[binding.Resource] = struct{}{}
		names = append(names, binding.Resource)
	}
	sort.Strings(names)
	var acquire func(int) error
	acquire = func(index int) error {
		if index == len(names) {
			return fn()
		}
		return withResourceLock(root, names[index], func() error { return acquire(index + 1) })
	}
	return acquire(0)
}

func CreateResource(root, kind, name string) (records.Resource, error) {
	var resource records.Resource
	err := withResourceLock(root, name, func() error {
		resource = records.Resource{
			Schema: 1, ID: records.ResourceID(name), Name: name, Kind: kind,
			Policy: map[string]string{}, Grants: []string{},
		}
		return records.CreateResource(root, resource)
	})
	return resource, err
}

func ListResources(root string) ([]records.Resource, error) {
	// The directory scan establishes the names in the snapshot. Each record is
	// then read under its Resource lock, so a concurrent grant cannot be observed
	// halfway through a lifecycle transition.
	candidates, err := records.ListResources(root)
	if err != nil {
		return nil, err
	}
	resources := make([]records.Resource, 0, len(candidates))
	for _, candidate := range candidates {
		var resource records.Resource
		err := withResourceLock(root, candidate.Name, func() error {
			var err error
			resource, err = records.LoadResource(root, candidate.Name)
			return err
		})
		if errors.Is(err, records.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		resources = append(resources, resource)
	}
	return resources, nil
}

func InspectResource(root, name string) (records.Resource, error) {
	var resource records.Resource
	err := withResourceLock(root, name, func() error {
		var err error
		resource, err = records.LoadResource(root, name)
		return err
	})
	return resource, err
}

func GrantResource(root, name, appID string) (records.Resource, error) {
	if err := requireResourceApp(root, appID); err != nil {
		return records.Resource{}, err
	}
	var resource records.Resource
	err := withResourceLock(root, name, func() error {
		var err error
		resource, err = records.LoadResource(root, name)
		if err != nil {
			return err
		}
		for _, grant := range resource.Grants {
			if grant == appID {
				return fmt.Errorf("%w: Resource %q already grants App %q", ErrResourceAlreadyGranted, name, appID)
			}
		}
		resource.Grants = append(resource.Grants, appID)
		if err := records.SaveResource(root, resource); err != nil {
			return err
		}
		return nil
	})
	return resource, err
}

func RevokeResource(root, name, appID string) (records.Resource, error) {
	if err := requireResourceApp(root, appID); err != nil {
		return records.Resource{}, err
	}
	var resource records.Resource
	err := withResourceLock(root, name, func() error {
		var err error
		resource, err = records.LoadResource(root, name)
		if err != nil {
			return err
		}
		for i, grant := range resource.Grants {
			if grant == appID {
				resource.Grants = append(resource.Grants[:i], resource.Grants[i+1:]...)
				if err := records.SaveResource(root, resource); err != nil {
					return err
				}
				return nil
			}
		}
		return fmt.Errorf("%w: Resource %q does not grant App %q", ErrResourceNotGranted, name, appID)
	})
	return resource, err
}

func RemoveResource(root, name string) error {
	return withResourceLock(root, name, func() error {
		resource, err := records.LoadResource(root, name)
		if err != nil {
			return err
		}
		if len(resource.Grants) != 0 {
			return &ResourceGrantsActiveError{Resource: name, Grants: append([]string(nil), resource.Grants...)}
		}
		containers, err := runningResourceContainers(root, resource.Name)
		if err != nil {
			return err
		}
		if len(containers) != 0 {
			return &ResourceRunningContainersError{Resource: name, Containers: containers}
		}
		if err := os.RemoveAll(filepath.Join(root, "resources", resource.ID)); err != nil {
			return err
		}
		return records.SyncDir(filepath.Join(root, "resources"))
	})
}

func runningResourceContainers(root, resourceName string) ([]string, error) {
	apps, err := records.ListApps(root)
	if err != nil {
		return nil, fmt.Errorf("resource remove refused: could not list Apps: %w", err)
	}
	containers := make([]string, 0)
	for _, app := range apps {
		observed, err := FindManaged(app.ID)
		if err != nil {
			return nil, fmt.Errorf("resource remove refused: could not observe managed containers for App %q: %w", app.ID, err)
		}
		for _, container := range observed {
			if container.Terminal || container.Labels["ship.managed"] != "true" || container.Labels["ship.app"] != app.ID {
				continue
			}
			versionID := container.Labels["ship.version"]
			if versionID == "" {
				continue
			}
			version, err := records.LoadVersion(root, app.ID, versionID)
			if err != nil {
				return nil, fmt.Errorf("resource remove refused: running container %q Version %q could not be loaded: %w", containerIdentity(container), versionID, err)
			}
			projects := false
			for _, binding := range version.Bindings {
				if binding.Resource == resourceName {
					projects = true
					break
				}
			}
			if projects {
				containers = append(containers, containerIdentity(container))
			}
		}
	}
	sort.Strings(containers)
	return containers, nil
}
func requireResourceApp(root, appID string) error {
	if !strings.HasPrefix(appID, "a_") {
		return fmt.Errorf("App %q is not valid", appID)
	}
	if _, err := records.LoadApp(root, strings.TrimPrefix(appID, "a_")); err != nil {
		if os.IsNotExist(err) {
			err = appNotFoundError{err: err}
		}
		return fmt.Errorf("App %q not found: %w", appID, err)
	}
	return nil
}
