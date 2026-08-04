package records

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"ship/internal/protocol"
)

var deploymentIDPattern = regexp.MustCompile(`^d_[1-9][0-9]*$`)

// Deployment is an immutable production selection. The caller must hold the
// App lock while allocating and publishing one.
type Deployment struct {
	Schema             int                `json:"schema"`
	ID                 string             `json:"id"`
	App                string             `json:"app"`
	Version            string             `json:"version"`
	Parent             string             `json:"parent,omitempty"`
	Actor              string             `json:"actor"`
	Sponsor            string             `json:"sponsor"`
	CreatedAt          protocol.Timestamp `json:"created_at"`
	Reason             string             `json:"reason,omitempty"`
	TriggerOperationID string             `json:"operation_id"`
}

func validateDeployment(d Deployment) error {
	if d.Schema != 1 || !deploymentIDPattern.MatchString(d.ID) {
		return errors.New("invalid Deployment schema or ID")
	}
	if _, err := validateID(d.App, "a_"); err != nil {
		return fmt.Errorf("invalid Deployment app: %w", err)
	}
	if !versionIDPattern.MatchString(d.Version) {
		return errors.New("invalid Deployment version")
	}
	if d.Parent != "" && !deploymentIDPattern.MatchString(d.Parent) {
		return errors.New("invalid Deployment parent")
	}
	if _, err := validateID(d.Actor, "m_"); err != nil {
		return fmt.Errorf("invalid Deployment actor: %w", err)
	}
	if _, err := validateID(d.Sponsor, "m_"); err != nil {
		return fmt.Errorf("invalid Deployment sponsor: %w", err)
	}
	if err := validateTime(d.CreatedAt); err != nil {
		return err
	}
	if err := validateOperationID(d.TriggerOperationID); err != nil {
		return errors.New("invalid Deployment operation ID")
	}
	return nil
}

// CreateDeployment publishes an immutable Deployment. The caller must hold
// the App lock.
func CreateDeployment(root string, d Deployment) error {
	if err := validateDeployment(d); err != nil {
		return err
	}
	b, err := encodeRecord(d)
	if err != nil {
		return err
	}
	return WriteImmutableFile(filepath.Join(root, "apps", d.App, "deployments", d.ID+".json"), b)
}

func LoadDeployment(root, appID, deploymentID string) (Deployment, error) {
	var d Deployment
	if _, err := validateID(appID, "a_"); err != nil || !deploymentIDPattern.MatchString(deploymentID) {
		return d, ErrInvalidID
	}
	err := readRecord(filepath.Join(root, "apps", appID, "deployments", deploymentID+".json"), &d, func() error {
		if d.App != appID || d.ID != deploymentID {
			return errors.New("Deployment identity mismatch")
		}
		return validateDeployment(d)
	})
	if os.IsNotExist(err) {
		return d, fmt.Errorf("%w: deployment %s", ErrNotFound, deploymentID)
	}
	return d, err
}

// NextDeploymentID returns the next monotonic ID. The caller must hold the App lock.
func NextDeploymentID(root, appID string) (string, error) {
	if _, err := validateID(appID, "a_"); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(filepath.Join(root, "apps", appID, "deployments"))
	if os.IsNotExist(err) {
		return "d_1", nil
	}
	if err != nil {
		return "", err
	}
	var max int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || !deploymentIDPattern.MatchString(strings.TrimSuffix(e.Name(), ".json")) {
			continue
		}
		n, _ := strconv.ParseInt(strings.TrimPrefix(strings.TrimSuffix(e.Name(), ".json"), "d_"), 10, 64)
		if n > max {
			max = n
		}
	}
	return "d_" + strconv.FormatInt(max+1, 10), nil
}

// WriteCurrent atomically selects the committed Deployment for an App.
func WriteCurrent(root, appID, deploymentID string) error {
	if _, err := validateID(appID, "a_"); err != nil {
		return err
	}
	if !deploymentIDPattern.MatchString(deploymentID) {
		return ErrInvalidID
	}
	return WriteMutableRef(filepath.Join(root, "apps", appID, "current"), []byte(deploymentID+"\n"))
}

// ReadCurrent reads the exact Deployment ID selected for an App.
func ReadCurrent(root, appID string) (string, error) {
	if _, err := validateID(appID, "a_"); err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(root, "apps", appID, "current"))
	if os.IsNotExist(err) {
		return "", fmt.Errorf("%w: current deployment for %s", ErrNotFound, appID)
	}
	if err != nil {
		return "", err
	}
	if len(b) < 2 || b[len(b)-1] != '\n' || !deploymentIDPattern.MatchString(string(b[:len(b)-1])) {
		return "", errors.New("invalid current ref")
	}
	return string(b[:len(b)-1]), nil
}
