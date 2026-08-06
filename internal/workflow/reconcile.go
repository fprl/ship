package workflow

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"syscall"
	"time"

	"ship/internal/manifest"
	"ship/internal/records"
	shipruntime "ship/internal/runtime"
)

// RunReconcile repairs runtime projections from committed durable intent. A
// bad App is reported and isolated; only box, lock, and edge failures escape.
func RunReconcile(root string) error {
	box, err := loadBoxConfig()
	if err != nil {
		return err
	}
	apps, err := records.ListApps(root)
	if err != nil {
		return err
	}
	for _, app := range apps {
		if err := records.WithAppLock(root, app.ID, func() error {
			reconcileApp(root, app, box)
			return nil
		}); err != nil {
			return err
		}
	}
	if err := activateAll(root, box.AdminSocket); err != nil {
		if edgeUnavailable(err) {
			log.Printf("ship reconcile: edge activation skipped: caddy not yet available; a following reconcile applies routes")
			return nil
		}
		return err
	}
	return nil
}

func edgeUnavailable(err error) bool {
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "no such file or directory") || strings.Contains(message, "connection refused")
}

func reconcileApp(root string, app records.App, box manifest.BoxConfig) {
	currentID, err := records.ReadCurrent(root, app.ID)
	if err != nil {
		logReconcileDegraded(app.ID, "committed current is unavailable", err)
		return
	}
	current, err := records.LoadDeployment(root, app.ID, currentID)
	if err != nil {
		logReconcileDegraded(app.ID, "current Deployment is unavailable", err)
		return
	}
	version, err := records.LoadVersion(root, app.ID, current.Version)
	if err != nil {
		logReconcileDegraded(app.ID, "current Version is unavailable", err)
		return
	}
	if err := shipruntime.ValidateBindings(root, version); err != nil {
		managed, observeErr := FindManaged(app.ID)
		if observeErr != nil {
			logReconcileDegraded(app.ID, "current Version start refused after Resource grant revalidation; existing executions could not be observed", fmt.Errorf("%v: %w", err, observeErr))
			return
		}
		running := 0
		for _, item := range managed {
			if item.Running {
				running++
			}
		}
		log.Printf("ship reconcile: degraded App=%s: %v; existing running executions observed=%d and retained", app.ID, err, running)
		return
	}

	managed, err := FindManaged(app.ID)
	if err != nil {
		logReconcileDegraded(app.ID, "managed executions could not be discovered", err)
		return
	}
	healthy := make([]shipruntime.ManagedContainer, 0, len(managed))
	for _, item := range managed {
		name := containerIdentity(item)
		if name == "" {
			logReconcileDegraded(app.ID, "managed execution has no ID", nil)
			continue
		}
		if !InspectHealthy(name) {
			if removeErr := RemoveExecution(name); removeErr != nil {
				logReconcileDegraded(app.ID, "broken execution could not be removed", removeErr)
				continue
			}
			log.Printf("ship reconcile: repaired App=%s Version=%s execution=%s: broken execution removed", app.ID, item.Labels["ship.version"], name)
			continue
		}
		healthy = append(healthy, item)
	}
	warmVersion := reconcileWarmParent(root, app.ID, current, box.RetentionParentsFor)
	currentContainers := make(map[string]string)
	for _, item := range healthy {
		if !item.Running || !exactIdentityAny(item, version) {
			continue
		}
		processName := item.Labels["ship.process"]
		if currentContainers[processName] == "" {
			currentContainers[processName] = containerIdentity(item)
		}
	}
	if len(currentContainers) < len(version.Processes) && !ImageExists(version.ImageDigest) {
		logReconcileDegraded(app.ID, "current Version image is missing: "+version.ImageDigest, nil)
		return
	}
	usable := make([]shipruntime.ManagedContainer, 0, len(healthy))
	for _, item := range healthy {
		if exactIdentityAny(item, version) && item.Running {
			usable = append(usable, item)
			continue
		}
		if warmVersion != "" && warmVersion != version.ID {
			parent, parentErr := records.LoadVersion(root, app.ID, warmVersion)
			if parentErr == nil && routedProcessIdentity(item, parent) {
				usable = append(usable, item)
				continue
			}
		}
		name := containerIdentity(item)
		if removeErr := RemoveExecution(name); removeErr != nil {
			logReconcileDegraded(app.ID, "stale execution could not be removed", removeErr)
		}
	}

	for _, process := range version.Processes {
		currentContainer := currentContainers[process.Name]
		if currentContainer == "" {
			var ensureErr error
			currentContainer, _, ensureErr = ensureProcessContainer(root, version, process.Name, usable)
			if ensureErr != nil {
				logReconcileDegraded(app.ID, "current execution could not be created", ensureErr)
				continue
			}
			currentContainers[process.Name] = currentContainer
		}
		port := 0
		var portErr error
		if process.Port > 0 {
			port, portErr = ObservedPort(currentContainer, process.Port)
		}
		if portErr != nil {
			logReconcileDegradedProcess(app.ID, version.ID, process.Name, "current execution port could not be observed", portErr)
		} else if readinessErr := ReadinessGate(version, process.Name, currentContainer, port); readinessErr != nil {
			// A known port remains routable even when the bounded health gate is
			// unhealthy. activateAll uses that observed port below.
			logReconcileDegradedProcess(app.ID, version.ID, process.Name, "current execution is unhealthy", readinessErr)
		}
	}
	// Reconcile repairs projections only; deploy step 9 exclusively performs retention.
}

func reconcileWarmParent(root, appID string, current records.Deployment, parentsFor time.Duration) string {
	if current.Parent == "" || time.Since(current.CreatedAt.Time) >= parentsFor {
		return ""
	}
	parent, err := records.LoadDeployment(root, appID, current.Parent)
	if err != nil {
		logReconcileDegraded(appID, "warm parent Deployment is unavailable", err)
		return ""
	}
	if _, err := records.LoadVersion(root, appID, parent.Version); err != nil {
		logReconcileDegraded(appID, "warm parent Version is unavailable", err)
		return ""
	}
	return parent.Version
}

func containerIdentity(item shipruntime.ManagedContainer) string {
	if item.ID != "" {
		return item.ID
	}
	return item.Name
}

func routedProcessIdentity(item shipruntime.ManagedContainer, v records.Version) bool {
	for _, process := range routedProcesses(v) {
		if exactIdentity(item, v, process.Name) {
			return true
		}
	}
	return false
}

func logReconcileDegraded(appID, message string, err error) {
	if err == nil {
		log.Printf("ship reconcile: degraded App=%s: %s", appID, message)
		return
	}
	log.Printf("ship reconcile: degraded App=%s: %s: %v", appID, message, err)
}

func logReconcileDegradedProcess(appID, versionID, process, message string, err error) {
	logReconcileDegraded(appID, fmt.Sprintf("Version=%s process=%s %s", versionID, process, message), err)
}
