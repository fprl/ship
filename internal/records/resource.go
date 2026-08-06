package records

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// Resource owns its grants. App records deliberately do not duplicate them.
type Resource struct {
	Schema int               `json:"schema"`
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Kind   string            `json:"kind"`
	Policy map[string]string `json:"policy"`
	Grants []string          `json:"grants"`
}

func ResourceID(name string) string {
	if !validSlug(name) {
		return ""
	}
	return "r_" + name
}

func validateResource(r Resource) error {
	name, err := validateID(r.ID, "r_")
	if err != nil || r.Name != name || ResourceID(r.Name) != r.ID {
		return fmt.Errorf("invalid Resource identity: id=%q name=%q", r.ID, r.Name)
	}
	if r.Schema != 1 {
		return errors.New("schema must equal 1")
	}
	if r.Kind != "volume" && r.Kind != "sqlite" {
		return fmt.Errorf("invalid Resource kind %q", r.Kind)
	}
	seen := make(map[string]bool, len(r.Grants))
	for _, app := range r.Grants {
		if _, err := validateID(app, "a_"); err != nil {
			return fmt.Errorf("invalid Resource grant: %w", err)
		}
		if seen[app] {
			return fmt.Errorf("duplicate Resource grant %q", app)
		}
		seen[app] = true
	}
	for key := range r.Policy {
		if key == "" {
			return errors.New("invalid Resource policy key")
		}
	}
	return nil
}

func resourcePath(root, name string) string {
	return filepath.Join(root, "resources", ResourceID(name), "resource.json")
}

func LoadResource(root, name string) (Resource, error) {
	var r Resource
	if !validSlug(name) {
		return r, fmt.Errorf("invalid Resource name %q", name)
	}
	err := readRecord(resourcePath(root, name), &r, func() error { return validateResource(r) })
	if os.IsNotExist(err) {
		return r, fmt.Errorf("%w: resource %s", ErrNotFound, name)
	}
	return r, err
}

// ListResources returns every strictly readable Resource in name order.
func ListResources(root string) ([]Resource, error) {
	entries, err := os.ReadDir(filepath.Join(root, "resources"))
	if os.IsNotExist(err) {
		return []Resource{}, nil
	}
	if err != nil {
		return nil, err
	}
	resources := make([]Resource, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			return nil, fmt.Errorf("invalid Resource directory entry %q", entry.Name())
		}
		name, err := validateID(entry.Name(), "r_")
		if err != nil {
			return nil, fmt.Errorf("invalid Resource directory %q: %w", entry.Name(), err)
		}
		r, err := LoadResource(root, name)
		if err != nil {
			return nil, err
		}
		resources = append(resources, r)
	}
	sort.Slice(resources, func(i, j int) bool { return resources[i].Name < resources[j].Name })
	return resources, nil
}

func CreateResource(root string, r Resource) error {
	if err := validateResource(r); err != nil {
		return err
	}
	sort.Strings(r.Grants)
	data, err := encodeRecord(r)
	if err != nil {
		return err
	}
	files := map[string][]byte{"resource.json": data}
	if r.Kind == "sqlite" {
		files["data/database.sqlite"] = []byte{}
	}
	if err := publishRecordDir(filepath.Join(root, "resources"), r.ID, files); err != nil {
		return err
	}
	if r.Kind == "volume" {
		dataDir := filepath.Join(root, "resources", r.ID, "data")
		if err := ensureDir(dataDir); err != nil {
			return err
		}
		if err := SyncDir(dataDir); err != nil {
			return err
		}
		return SyncDir(filepath.Dir(dataDir))
	}
	return nil
}

func SaveResource(root string, r Resource) error {
	if err := validateResource(r); err != nil {
		return err
	}
	sort.Strings(r.Grants)
	data, err := encodeRecord(r)
	if err != nil {
		return err
	}
	return WriteMutableRef(resourcePath(root, r.Name), data)
}

func GrantResource(root, name, appID string) error {
	r, err := LoadResource(root, name)
	if err != nil {
		return err
	}
	if _, err := validateID(appID, "a_"); err != nil {
		return err
	}
	for _, grant := range r.Grants {
		if grant == appID {
			return fmt.Errorf("Resource %s already grants App %s", name, appID)
		}
	}
	r.Grants = append(r.Grants, appID)
	return SaveResource(root, r)
}

func RevokeResource(root, name, appID string) error {
	r, err := LoadResource(root, name)
	if err != nil {
		return err
	}
	if _, err := validateID(appID, "a_"); err != nil {
		return err
	}
	for i, grant := range r.Grants {
		if grant == appID {
			r.Grants = append(r.Grants[:i], r.Grants[i+1:]...)
			return SaveResource(root, r)
		}
	}
	return fmt.Errorf("Resource %s does not grant App %s", name, appID)
}
