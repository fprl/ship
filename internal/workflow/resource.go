package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
	"ship/internal/records"
)

var (
	ErrResourceAlreadyGranted = errors.New("Resource already grants App")
	ErrResourceNotGranted     = errors.New("Resource does not grant App")
	ErrResourceHasGrants      = errors.New("Resource still has App grants")
)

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

func withResourceLock(root, name string, fn func() error) error {
	if fn == nil {
		return errors.New("nil Resource lock callback")
	}
	id := records.ResourceID(name)
	if id == "" {
		return fmt.Errorf("invalid Resource name %q", name)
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
		if err := records.GrantResource(root, name, appID); err != nil {
			return err
		}
		resource, err = records.LoadResource(root, name)
		return err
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
		found := false
		for _, grant := range resource.Grants {
			if grant == appID {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%w: Resource %q does not grant App %q", ErrResourceNotGranted, name, appID)
		}
		if err := records.RevokeResource(root, name, appID); err != nil {
			return err
		}
		resource, err = records.LoadResource(root, name)
		return err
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
		if err := os.RemoveAll(filepath.Join(root, "resources", resource.ID)); err != nil {
			return err
		}
		return records.SyncDir(filepath.Join(root, "resources"))
	})
}

func requireResourceApp(root, appID string) error {
	if !strings.HasPrefix(appID, "a_") {
		return fmt.Errorf("App %q is not valid", appID)
	}
	if _, err := records.LoadApp(root, strings.TrimPrefix(appID, "a_")); err != nil {
		return fmt.Errorf("App %q not found: %w", appID, err)
	}
	return nil
}
