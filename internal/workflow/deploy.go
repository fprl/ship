// Package workflow owns imperative product transitions. It coordinates the
// effect-owning packages and never becomes a source of durable state itself.
package workflow

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"ship/internal/edge"
	"ship/internal/manifest"
	"ship/internal/protocol"
	"ship/internal/records"
	"ship/internal/runtime"
)

const defaultBoxConfig = "/etc/ship/box.toml"

var (
	CreateProcessContainer = runtime.CreateProcessContainer
	ObservedPort           = runtime.ObservedPort
	ReadinessGate          = runtime.ReadinessGate
	ImageExists            = runtime.ImageExists
	RemoveExecution        = runtime.RemoveExecution
	InspectHealthy         = runtime.InspectHealthy
	FindManaged            = runtime.FindManaged
	CompileProjection      = edge.CompileProjection
	ActivateProjection     = edge.Activate

	watchDeadline = 30 * time.Second
	watchEvery    = time.Second
	WatchServing  = watchServing
)

type stageFailure struct {
	stage string
	code  string
	msg   string
	err   error
}

func (e *stageFailure) Error() string {
	if e.err == nil {
		return e.msg
	}
	return e.msg + ": " + e.err.Error()
}

func (e *stageFailure) Unwrap() error { return e.err }

// RunDeploy performs one routed-process deployment. The parent routed
// container is deliberately left running as a warm parent until step 9.
func RunDeploy(root string, op records.OperationRequest) error {
	return runDeploymentOperation(root, op, "deploy")
}

// RunRollback selects the current Deployment's parent and runs the same
// deployment procedure as deploy, recording rollback as the new intent.
func RunRollback(root string, op records.OperationRequest) error {
	return runDeploymentOperation(root, op, "rollback")
}

func runDeploymentOperation(root string, op records.OperationRequest, reason string) error {
	start := time.Now().UTC()
	payload, warning, err := runDeployment(root, op, reason)
	if err != nil {
		var failure *stageFailure
		stage, code, message := "validate", "deploy_failed", "deploy failed"
		if errors.As(err, &failure) {
			stage, code, message = failure.stage, failure.code, failure.msg
		}
		if writeErr := writeResult(root, op, start, stage, false, code, message, payload, nil); writeErr != nil {
			return fmt.Errorf("%v; write terminal result: %w", err, writeErr)
		}
		return err
	}
	if writeErr := writeResult(root, op, start, "watch", true, "", "", payload, warning); writeErr != nil {
		return writeErr
	}
	return nil
}

func runDeployment(root string, op records.OperationRequest, reason string) (records.OperationPayload, error, error) {
	appName := strings.TrimPrefix(op.App, "a_")
	if appName == op.App || appName == "" {
		return records.OperationPayload{}, nil, &stageFailure{stage: "validate", code: "invalid_app", msg: reason + " App is invalid"}
	}
	var payload records.OperationPayload
	var retentionWarning error
	err := records.WithAppLock(root, op.App, func() error {
		versionID := op.Tree // OperationRequest predates deploy; Tree is its immutable target slot.
		rollbackParent := ""
		if reason == "rollback" {
			var err error
			rollbackParent, versionID, err = rollbackTarget(root, op.App)
			if err != nil {
				return &stageFailure{stage: "validate", code: "rollback_unavailable", msg: "rollback requires a current Deployment with a parent Version", err: err}
			}
		}
		if versionID == "" {
			return &stageFailure{stage: "validate", code: "version_required", msg: reason + " Version is required"}
		}
		payload.VersionID = versionID
		v, err := records.LoadVersion(root, op.App, versionID)
		if err != nil {
			return &stageFailure{stage: "validate", code: "version_not_found", msg: "target Version could not be loaded", err: err}
		}
		box, err := loadBoxConfig()
		if err != nil {
			return &stageFailure{stage: "validate", code: "box_config_invalid", msg: "box configuration could not be loaded", err: err}
		}
		expectedHost := appName + "." + box.Domain
		if len(v.Routes) != 1 || v.Routes[0].Host != expectedHost {
			return &stageFailure{stage: "validate", code: "route_host_refused", msg: "Version route host is not the auto-granted App subdomain"}
		}

		initialCurrent, currentErr := records.ReadCurrent(root, op.App)
		if errors.Is(currentErr, records.ErrNotFound) {
			initialCurrent = ""
		} else if currentErr != nil {
			return &stageFailure{stage: "validate", code: "current_invalid", msg: "current production selection could not be read", err: currentErr}
		}
		currentVersion := ""
		if initialCurrent != "" {
			currentDeployment, loadErr := records.LoadDeployment(root, op.App, initialCurrent)
			if loadErr != nil {
				return &stageFailure{stage: "validate", code: "current_invalid", msg: "current Deployment could not be loaded", err: loadErr}
			}
			currentVersion = currentDeployment.Version
		}
		candidateKept := false
		containers, cleanupCandidate, err := candidate(v, currentVersion)
		if cleanupCandidate {
			defer func() {
				if !candidateKept {
					for _, container := range containers {
						if removeErr := RemoveExecution(container); removeErr != nil {
							log.Printf("ship deploy: candidate cleanup failed container=%s error=%v", container, removeErr)
						}
					}
				}
			}()
		}
		if err != nil {
			return &stageFailure{stage: "candidate", code: "candidate_failed", msg: "candidate could not become ready", err: err}
		}
		deploymentID, err := records.NextDeploymentID(root, op.App)
		if err != nil {
			return &stageFailure{stage: "commit", code: "commit_failed", msg: "Deployment ID could not be allocated", err: err}
		}
		parent := rollbackParent
		parentErr := error(nil)
		if parent == "" {
			parent, parentErr = records.ReadCurrent(root, op.App)
		}
		if errors.Is(parentErr, records.ErrNotFound) {
			parent = ""
		} else if parentErr != nil {
			return &stageFailure{stage: "commit", code: "current_invalid", msg: "parent production selection could not be read", err: parentErr}
		}
		d := records.Deployment{Schema: 1, ID: deploymentID, App: op.App, Version: v.ID, Parent: parent, Actor: op.Actor, Sponsor: op.Sponsor, CreatedAt: protocol.NewTimestamp(time.Now().UTC()), Reason: reason, TriggerOperationID: op.ID}
		if err := records.CreateDeployment(root, d); err != nil {
			return &stageFailure{stage: "commit", code: "commit_failed", msg: "Deployment record could not be written", err: err}
		}
		if err := records.WriteCurrent(root, op.App, deploymentID); err != nil {
			return &stageFailure{stage: "commit", code: "commit_failed", msg: "current selection could not be written", err: err}
		}

		candidateKept = true
		if err := activateAll(root, box.AdminSocket); err != nil {
			return &stageFailure{stage: "edge", code: "serves_error", msg: "Caddy projection could not be activated", err: err}
		}
		if err := WatchServing(v.Routes[0].Host); err != nil {
			return &stageFailure{stage: "watch", code: "serves_error", msg: "serving health did not recover", err: err}
		}
		payload = records.OperationPayload{VersionID: v.ID, DeploymentID: deploymentID, ImageDigest: v.ImageDigest}
		if err := EnforceRetention(root, records.App{ID: op.App}, box, d); err != nil {
			retentionWarning = err
			log.Printf("ship deploy: retention degraded App=%s: %v", op.App, err)
		}
		return nil
	})
	return payload, retentionWarning, err
}

func rollbackTarget(root, appID string) (currentDeployment, versionID string, err error) {
	_, versionID, err = records.ParentVersion(root, appID)
	if err != nil {
		return "", "", err
	}
	currentDeployment, err = records.ReadCurrent(root, appID)
	if err != nil {
		return "", "", err
	}
	return currentDeployment, versionID, nil
}

func candidate(v records.Version, currentVersion string) ([]string, bool, error) {
	managed, err := FindManaged(v.App)
	if err != nil {
		return nil, false, err
	}
	routed := routedProcesses(v)
	if len(routed) == 0 {
		return nil, false, errors.New("Version has no routed process")
	}
	containers := make([]string, 0, len(routed))
	created := false
	for _, process := range routed {
		found := false
		for _, item := range managed {
			if !item.Running || !exactIdentity(item, v, process.Name) {
				continue
			}
			name := item.ID
			if name == "" {
				name = item.Name
			}
			port, err := ObservedPort(name, process.Port)
			if err != nil {
				return containers, currentVersion != v.ID, err
			}
			if err := ReadinessGate(v, process.Name, name, port); err != nil {
				return containers, currentVersion != v.ID, err
			}
			containers = append(containers, name)
			found = true
			break
		}
		if found {
			continue
		}
		name, err := CreateProcessContainer(v, process.Name)
		if err != nil {
			return containers, true, err
		}
		created = true
		containers = append(containers, name)
		port, err := ObservedPort(name, process.Port)
		if err != nil {
			return containers, true, err
		}
		if err := ReadinessGate(v, process.Name, name, port); err != nil {
			return containers, true, err
		}
	}
	return containers, created || currentVersion != v.ID, nil
}

func exactIdentity(item runtime.ManagedContainer, v records.Version, processName string) bool {
	return item.Labels["ship.managed"] == "true" && item.Labels["ship.app"] == v.App && item.Labels["ship.version"] == v.ID && item.Labels["ship.process"] == processName && item.Labels["ship.spec"] == v.SpecDigest
}

func routedProcesses(v records.Version) []records.Process {
	routed := make(map[string]bool, len(v.Routes))
	for _, route := range v.Routes {
		routed[route.Process] = true
	}
	processes := make([]records.Process, 0, len(routed))
	for _, process := range v.Processes {
		if routed[process.Name] {
			processes = append(processes, process)
		}
	}
	return processes
}

func anyProcessIdentity(item runtime.ManagedContainer, v records.Version) bool {
	for _, process := range routedProcesses(v) {
		if exactIdentity(item, v, process.Name) {
			return true
		}
	}
	return false
}

func activateAll(root, socket string) error {
	var activationErr error
	err := records.WithEdgeLock(root, func() error {
		apps, err := records.ListApps(root)
		if err != nil {
			return err
		}
		inputs := make([]edge.AppInput, 0, len(apps))
		for _, app := range apps {
			current, err := records.ReadCurrent(root, app.ID)
			if errors.Is(err, records.ErrNotFound) {
				log.Printf("ship deploy: degraded App=%s, current selection is absent", app.ID)
				continue
			}
			if err != nil {
				log.Printf("ship deploy: degraded App=%s, current selection could not be read: %v", app.ID, err)
				continue
			}
			d, err := records.LoadDeployment(root, app.ID, current)
			if err != nil {
				log.Printf("ship deploy: degraded App=%s, current Deployment could not be loaded: %v", app.ID, err)
				continue
			}
			v, err := records.LoadVersion(root, app.ID, d.Version)
			if err != nil {
				log.Printf("ship deploy: degraded App=%s, current Version could not be loaded: %v", app.ID, err)
				continue
			}
			input := edge.AppInput{AppID: app.ID, DeploymentID: d.ID, VersionID: v.ID, Routes: v.Routes, ProcessPorts: map[string]int{}}
			managed, findErr := FindManaged(app.ID)
			if findErr != nil {
				log.Printf("ship deploy: degraded App=%s, managed executions could not be discovered: %v", app.ID, findErr)
				continue
			}
			found := true
			for _, process := range routedProcesses(v) {
				processFound := false
				for _, item := range managed {
					if !item.Running || !exactIdentity(item, v, process.Name) {
						continue
					}
					name := item.ID
					if name == "" {
						name = item.Name
					}
					port, portErr := ObservedPort(name, process.Port)
					if portErr != nil {
						log.Printf("ship deploy: degraded App=%s Version=%s process=%s, port observation failed: %v", app.ID, v.ID, process.Name, portErr)
						found = false
						break
					}
					input.ProcessPorts[process.Name] = port
					processFound = true
					break
				}
				if !processFound {
					found = false
					break
				}
			}
			if !found {
				log.Printf("ship deploy: degraded App=%s Version=%s, current routed container is absent or dead", app.ID, v.ID)
				input.Routes = nil
			}
			inputs = append(inputs, input)
		}
		projection, err := CompileProjection(inputs)
		if err != nil {
			return err
		}
		activationErr = ActivateProjection(socket, projection)
		return activationErr
	})
	return err
}

func loadBoxConfig() (manifest.BoxConfig, error) {
	path := os.Getenv("SHIP_BOX_CONFIG")
	if path == "" {
		path = defaultBoxConfig
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return manifest.BoxConfig{}, err
	}
	return manifest.ParseBoxConfig(b)
}

func watchServing(host string) error {
	client := &http.Client{Timeout: watchEvery, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return watchServingWith(host, client.Do)
}

func watchServingWith(host string, do func(*http.Request) (*http.Response, error)) error {
	deadline := time.Now().Add(watchDeadline)
	for {
		req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:80/", nil)
		if err == nil {
			req.Host = host
			resp, requestErr := do(req)
			if requestErr == nil {
				if resp != nil && resp.Body != nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
				}
				if resp != nil && resp.StatusCode >= 200 && resp.StatusCode <= 299 {
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return errors.New("serving deadline exceeded")
		}
		time.Sleep(watchEvery)
	}
}

func writeResult(root string, op records.OperationRequest, start time.Time, stage string, success bool, code, message string, payload records.OperationPayload, warning error) error {
	result := records.OperationResult{Schema: 1, ID: op.ID, Action: op.Action, Success: success, StartTime: protocol.NewTimestamp(start), EndTime: protocol.NewTimestamp(time.Now().UTC()), Stage: stage, Payload: payload}
	if warning != nil {
		result.Stage = "retention_degraded"
		log.Printf("ship operation: retention warning operation=%s: %v", op.ID, warning)
	}
	if !success {
		result.Error = &records.OperationError{Code: code, Message: message}
	}
	return records.WriteOperationResult(root, result)
}
