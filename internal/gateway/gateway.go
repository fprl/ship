// Package gateway implements the box-side forced-command entry points.
package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"ship/internal/manifest"
	"ship/internal/protocol"
	"ship/internal/records"
	"ship/internal/runtime"
	"ship/internal/version"
	"ship/internal/workflow"
)

const defaultStorageRoot = "/var/lib/ship"

// maxGatewayInput is the header line and its terminator. Source travels by git
// push (SPEC §7), so the gateway never buffers a large body, and authorization
// can no longer be preceded by an expensive read.
const maxGatewayInput = protocol.MaxHeaderBytes + 1

// systemdRun is the only gateway-owned external runner. Tests replace it to
// verify launch ordering without requiring systemd on the development host.
var systemdRun = func(args ...string) error {
	cmd := exec.Command("systemd-run", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return fmt.Errorf("%w: %s", err, message)
		}
		return err
	}
	return nil
}

// systemdUnitActive is the only gateway-owned unit state query. Tests replace
// it to verify retry behavior without requiring systemd on the development
// host.
var systemdUnitActive = func(unit string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", unit).Run() == nil
}

var authorizedKeysFile = "/etc/ship/authorized_keys"

// Run reads one bounded request and writes exactly one response line. The
// SHIP_STORAGE_ROOT override exists only for tests; production defaults to
// /var/lib/ship.
func Run(identityID string, stdin io.Reader, stdout io.Writer) error {
	root := storageRoot()
	data, err := readBounded(stdin, maxGatewayInput)
	if err != nil {
		return protocol.EncodeResponse(stdout, failure("unknown", protocol.CodeProtocolViolation, "invalid request"))
	}
	req, _, err := protocol.DecodeRequest(data)
	if err != nil {
		return protocol.EncodeResponse(stdout, failure("unknown", errorCode(err), safeError(err)))
	}
	// Authorization is deliberately before action dispatch and all writes.
	member, err := records.LoadMember(root, identityID)
	if err != nil || member.Role != "owner" {
		return protocol.EncodeResponse(stdout, failure(req.RequestID, protocol.CodeUnauthorized, "identity is not authorized"))
	}

	response := dispatch(root, member, req)
	return protocol.EncodeResponse(stdout, response)
}

func storageRoot() string {
	if root := os.Getenv("SHIP_STORAGE_ROOT"); root != "" {
		return root
	}
	return defaultStorageRoot
}

// RunOperation is the stable transient-unit entry point. The CLI invokes this
// from `ship _operation-run <operation-id>`.
func RunOperation(operationID string) error {
	root := storageRoot()
	op, err := records.LoadOperationRequest(root, operationID)
	if err != nil {
		return err
	}
	switch op.Action {
	case "version.create":
		return version.RunOperation(operationID)
	case "deploy":
		return workflow.RunDeploy(root, op)
	case "rollback":
		return workflow.RunRollback(root, op)
	default:
		return fmt.Errorf("unsupported operation action %q", op.Action)
	}
}

// RunReconcile is the fixed box-side entry used by the boot barrier and the
// periodic timer. The harness installs this unit contract:
// ship-boot-barrier.service is a oneshot with ExecStart=/usr/local/bin/ship
// _reconcile and WantedBy=multi-user.target; podman-restart.service and
// caddy.service drop-ins both Require and follow that barrier; and
// ship-routes.service is a oneshot with Requires=ship-boot-barrier.service
// caddy.service, After=ship-boot-barrier.service caddy.service,
// WantedBy=multi-user.target, and ExecStart=/usr/local/bin/ship _reconcile;
// it runs the same workflow again once Caddy is up. ship-reconcile.timer
// invokes a ship-reconcile.service every five minutes; the periodic timer is
// unchanged.
// Version URLs and candidates are absent by design: SPEC §13 reconcile accepts
// no candidate or watch phase.
func RunReconcile() error {
	return workflow.RunReconcile(storageRoot())
}

func readBounded(r io.Reader, limit int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errors.New("request is too large")
	}
	return b, nil
}

func dispatch(root string, member records.Member, req protocol.Request) protocol.Response {
	switch req.Action {
	case "app.create":
		args := req.TypedArgs().(*protocol.AppCreateArgs)
		if records.AppID(args.Name) == "" {
			return failure(req.RequestID, protocol.CodeInvalidName, "invalid App name")
		}
		now := protocol.NewTimestamp(time.Now().UTC())
		a := records.App{Schema: 1, ID: records.AppID(args.Name), Name: args.Name, CreatedAt: now, Creator: member.ID, Sponsor: member.ID}
		if err := records.CreateApp(root, a); err != nil {
			if errors.Is(err, records.ErrAlreadyExists) {
				return failure(req.RequestID, protocol.CodeAlreadyExists, "App already exists")
			}
			return failure(req.RequestID, protocol.CodeProtocolViolation, "could not create App")
		}
		return protocol.NewAppResult(req.RequestID, protocol.AppRecordResult{ID: a.ID, Name: a.Name, CreatedAt: a.CreatedAt, Creator: a.Creator, Sponsor: a.Sponsor})
	case "app.inspect":
		args := req.TypedArgs().(*protocol.AppInspectArgs)
		a, err := records.LoadApp(root, args.Name)
		if err != nil {
			if os.IsNotExist(err) {
				return failure(req.RequestID, protocol.CodeNotFound, "App not found")
			}
			if records.AppID(args.Name) == "" {
				return failure(req.RequestID, protocol.CodeInvalidName, "invalid App name")
			}
			return failure(req.RequestID, protocol.CodeNotFound, "App not found")
		}
		return inspectApp(root, req.RequestID, a)
	case "version.create":
		args := req.TypedArgs().(*protocol.VersionCreateArgs)
		return createVersion(root, member, req, *args)
	case "operation.inspect":
		args := req.TypedArgs().(*protocol.OperationInspectArgs)
		return inspectOperation(root, req.RequestID, args.Operation)
	case "deploy":
		args := req.TypedArgs().(*protocol.DeployArgs)
		return createOperation(root, member, req, "deploy", args.Version, "")
	case "rollback":
		return createOperation(root, member, req, "rollback", "", "")
	case "version.list":
		return listVersions(root, req.RequestID, req.App)
	case "version.inspect":
		args := req.TypedArgs().(*protocol.VersionInspectArgs)
		return inspectVersion(root, req.RequestID, req.App, args.Version)
	case "deployment.list":
		return listDeployments(root, req.RequestID, req.App)
	case "resource.create":
		args := req.TypedArgs().(*protocol.ResourceCreateArgs)
		resource, err := workflow.CreateResource(root, args.Kind, args.Name)
		return resourceResponse(req.RequestID, "create Resource", resource, err)
	case "resource.list":
		resources, err := workflow.ListResources(root)
		if err != nil {
			return resourceError(req.RequestID, "list Resources", err)
		}
		return protocol.NewResult(req.RequestID, protocol.ResourceListResult{Resources: resourceResults(resources)})
	case "resource.inspect":
		args := req.TypedArgs().(*protocol.ResourceInspectArgs)
		resource, err := workflow.InspectResource(root, args.Name)
		if err != nil {
			return resourceError(req.RequestID, "inspect Resource", err)
		}
		return protocol.NewResult(req.RequestID, resourceResult(resource))
	case "resource.grant":
		args := req.TypedArgs().(*protocol.ResourceGrantArgs)
		resource, err := workflow.GrantResource(root, args.Name, records.AppID(args.App))
		return resourceResponse(req.RequestID, "grant Resource", resource, err)
	case "resource.revoke":
		args := req.TypedArgs().(*protocol.ResourceRevokeArgs)
		resource, err := workflow.RevokeResource(root, args.Name, records.AppID(args.App))
		return resourceResponse(req.RequestID, "revoke Resource", resource, err)
	case "resource.remove":
		args := req.TypedArgs().(*protocol.ResourceRemoveArgs)
		if err := workflow.RemoveResource(root, args.Name); err != nil {
			return resourceError(req.RequestID, "remove Resource", err)
		}
		return protocol.NewResult(req.RequestID, protocol.ResourceRemoveResult{Name: args.Name})
	default:
		return failure(req.RequestID, protocol.CodeUnsupported, "action is not supported")
	}
}

func resourceResponse(requestID, operation string, resource records.Resource, err error) protocol.Response {
	if err != nil {
		return resourceError(requestID, operation, err)
	}
	return protocol.NewResult(requestID, resourceResult(resource))
}

func resourceResult(resource records.Resource) protocol.ResourceResult {
	return protocol.ResourceResult{ID: resource.ID, Name: resource.Name, Kind: resource.Kind, Policy: resource.Policy, Grants: resource.Grants}
}

func resourceResults(resources []records.Resource) []protocol.ResourceResult {
	result := make([]protocol.ResourceResult, len(resources))
	for i, resource := range resources {
		result[i] = resourceResult(resource)
	}
	return result
}

func resourceError(requestID, operation string, err error) protocol.Response {
	code := protocol.CodeProtocolViolation
	message := fmt.Sprintf("could not %s", operation)
	switch {
	case errors.Is(err, records.ErrAlreadyExists):
		code, message = protocol.CodeAlreadyExists, "Resource already exists"
	case errors.Is(err, records.ErrNotFound):
		code, message = protocol.CodeNotFound, "Resource or App not found"
	case errors.Is(err, workflow.ErrResourceAlreadyGranted):
		code, message = protocol.CodeAlreadyExists, err.Error()
	case errors.Is(err, workflow.ErrResourceNotGranted):
		code, message = protocol.CodeNotFound, err.Error()
	case errors.Is(err, workflow.ErrResourceHasGrants):
		code, message = protocol.CodeProtocolViolation, err.Error()
	case errors.Is(err, workflow.ErrResourceInUse):
		code, message = protocol.CodeProtocolViolation, err.Error()
	case errors.Is(err, records.ErrInvalidResourceName):
		code, message = protocol.CodeInvalidName, err.Error()
	case errors.Is(err, records.ErrAppNotFound):
		code, message = protocol.CodeNotFound, err.Error()
	}
	return failure(requestID, code, message)
}

func requireApp(root, app string) (records.App, error) {
	if records.AppID(app) == "" {
		return records.App{}, records.ErrNotFound
	}
	return records.LoadApp(root, app)
}

func listVersions(root, requestID, app string) protocol.Response {
	if _, err := requireApp(root, app); err != nil {
		return failure(requestID, protocol.CodeNotFound, "App not found")
	}
	versions, err := records.ListVersions(root, records.AppID(app))
	if err != nil {
		return failure(requestID, protocol.CodeProtocolViolation, "could not list Versions")
	}
	items := make([]protocol.VersionSummary, 0, len(versions))
	for _, v := range versions {
		items = append(items, protocol.VersionSummary{ID: v.ID, CreatedAt: v.CreatedAt, Actor: v.Actor, Message: v.Message, ImageDigest: v.ImageDigest, SourceCommit: v.SourceCommit, SourceRequest: v.SourceRequest})
	}
	return protocol.NewResult(requestID, protocol.VersionListResult{Versions: items})
}

func inspectVersion(root, requestID, app, versionID string) protocol.Response {
	if _, err := requireApp(root, app); err != nil {
		return failure(requestID, protocol.CodeNotFound, "App not found")
	}
	v, err := records.LoadVersion(root, records.AppID(app), versionID)
	if err != nil {
		if errors.Is(err, records.ErrNotFound) || errors.Is(err, records.ErrInvalidID) {
			return failure(requestID, protocol.CodeNotFound, "Version not found")
		}
		return failure(requestID, protocol.CodeProtocolViolation, "could not inspect Version")
	}
	processes := make([]protocol.VersionProcess, 0, len(v.Processes))
	for _, process := range v.Processes {
		processes = append(processes, protocol.VersionProcess{
			Name: process.Name, CommandForm: process.CommandForm, Shell: process.Shell, Exec: process.Exec, Port: process.Port,
			Limits: versionLimits(process.Limits), HealthcheckHTTP: process.HealthcheckHTTP,
		})
	}
	return protocol.NewResult(requestID, protocol.VersionInspectResult{Version: protocol.VersionProjection{
		Schema: v.Schema, ID: v.ID, App: v.App, CreatedAt: v.CreatedAt, Actor: v.Actor, Sponsor: v.Sponsor, Message: v.Message,
		SourceCommit: v.SourceCommit, SourceRequest: v.SourceRequest, ClientVersion: v.ClientVersion, ImageDigest: v.ImageDigest, Processes: processes,
		Routes: versionRoutes(v.Routes), Vars: v.Vars, SpecDigest: v.SpecDigest,
	}})
}

func versionLimits(l *records.ProcessLimits) *protocol.ProcessLimits {
	if l == nil {
		return nil
	}
	return &protocol.ProcessLimits{Memory: l.Memory, CPU: l.CPU}
}
func versionRoutes(routes []records.Route) []protocol.VersionRoute {
	out := make([]protocol.VersionRoute, 0, len(routes))
	for _, r := range routes {
		out = append(out, protocol.VersionRoute{Name: r.Name, Host: r.Host, Path: r.Path, Process: r.Process})
	}
	return out
}

func listDeployments(root, requestID, app string) protocol.Response {
	if _, err := requireApp(root, app); err != nil {
		return failure(requestID, protocol.CodeNotFound, "App not found")
	}
	deployments, err := records.ListDeployments(root, records.AppID(app))
	if err != nil {
		return failure(requestID, protocol.CodeProtocolViolation, "could not list Deployments")
	}
	items := make([]protocol.DeploymentSummary, 0, len(deployments))
	for _, d := range deployments {
		items = append(items, protocol.DeploymentSummary{ID: d.ID, Version: d.Version, Parent: d.Parent, Actor: d.Actor, CreatedAt: d.CreatedAt, Reason: d.Reason, TriggerOperation: d.TriggerOperationID})
	}
	return protocol.NewResult(requestID, protocol.DeploymentListResult{Deployments: items})
}

// createVersion accepts a build request only when the App's upload ref for this
// source request points at exactly the claimed commit. That an object exists in
// the repository is not authority to build it (P9b).
func createVersion(root string, member records.Member, req protocol.Request, args protocol.VersionCreateArgs) protocol.Response {
	appID := records.AppID(req.App)
	if appID == "" {
		return failure(req.RequestID, protocol.CodeInvalidName, "invalid App name")
	}
	if _, err := records.LoadApp(root, req.App); err != nil {
		return failure(req.RequestID, protocol.CodeNotFound, "App not found")
	}
	// Idempotency is a lookup over the durable request, not an operation ID
	// chosen by the client. Hold the App lock so concurrent first submissions
	// cannot both pass the lookup and publish separate operations.
	var response protocol.Response
	var found bool
	if err := records.WithAppLock(root, appID, func() error {
		operation, ok, err := findVersionOperation(root, appID, args.SourceRequest, args.Commit)
		if err != nil {
			return err
		}
		if ok {
			response = resumeVersionOperation(root, req.RequestID, operation)
			found = true
		}
		return nil
	}); err != nil {
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not inspect existing operations")
	}
	if found {
		return response
	}

	repo, err := version.EnsureAppRepo(root, appID)
	if err != nil {
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not open App source repository")
	}
	bound := version.UploadRefCommit(repo, args.SourceRequest)
	if bound == "" {
		return failure(req.RequestID, protocol.CodeNotFound, "no uploaded source for this request; push again")
	}
	if bound != args.Commit {
		return failure(req.RequestID, protocol.CodeProtocolViolation, "uploaded source does not match the requested commit")
	}
	if err := version.InspectCommitContent(repo, bound); err != nil {
		var refusal *version.ContentRefusalError
		if errors.As(err, &refusal) {
			return failure(req.RequestID, protocol.CodeUnsupported, refusal.Error())
		}
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not inspect uploaded source")
	}
	if err := validateVersionBindings(root, repo, bound, appID); err != nil {
		var refusal *bindingRefusalError
		if errors.As(err, &refusal) {
			code := protocol.CodeProtocolViolation
			if errors.Is(err, errBindingResourceNotFound) {
				code = protocol.CodeNotFound
			} else if errors.Is(err, errBindingResourceNotGranted) {
				code = protocol.CodeUnauthorized
			}
			return failure(req.RequestID, code, refusal.Error())
		}
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not inspect Version Resource bindings")
	}
	// The repository check is outside the lock because EnsureAppRepo takes the
	// same App lock. Recheck the idempotency key after it, then create the
	// server-allocated operation while still holding the lock.
	if err := records.WithAppLock(root, appID, func() error {
		operation, ok, err := findVersionOperation(root, appID, args.SourceRequest, args.Commit)
		if err != nil {
			return err
		}
		if ok {
			response = resumeVersionOperation(root, req.RequestID, operation)
			found = true
			return nil
		}
		response = createOperationRecord(root, member, req, "version.create", args)
		return nil
	}); err != nil {
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not create operation")
	}
	return response
}

var (
	errBindingResourceNotFound   = errors.New("Version binding Resource not found")
	errBindingResourceNotGranted = errors.New("Version binding Resource is not granted")
	errBindingNamespaceCollision = errors.New("Version binding collides with a variable")
)

type bindingRefusalError struct {
	binding  string
	resource string
	app      string
	cause    error
}

func (e *bindingRefusalError) Error() string {
	switch e.cause {
	case errBindingResourceNotFound:
		return fmt.Sprintf("version.create refused: binding %s names unknown Resource %q", e.binding, e.resource)
	case errBindingResourceNotGranted:
		return fmt.Sprintf("version.create refused: binding %s requires Resource %q to grant App %q", e.binding, e.resource, e.app)
	case errBindingNamespaceCollision:
		return fmt.Sprintf("version.create refused: binding %s collides with a variable of the same name", e.binding)
	default:
		return fmt.Sprintf("version.create refused: binding %s is invalid", e.binding)
	}
}

func (e *bindingRefusalError) Unwrap() error { return e.cause }

func validateVersionBindings(root, repo, commit, appID string) error {
	data, err := version.GitRun(context.Background(), repo, nil, nil, "show", commit+":app.toml")
	if err != nil {
		return fmt.Errorf("read app.toml from commit: %w", err)
	}
	parsed, err := manifest.ParseAppManifest(data)
	if err != nil {
		var validation *manifest.ValidationError
		if errors.As(err, &validation) {
			for _, field := range validation.Errors {
				if strings.HasPrefix(field.Field, "bindings.") && field.Code == manifest.FieldErrorCollision {
					return &bindingRefusalError{binding: strings.TrimPrefix(field.Field, "bindings."), cause: errBindingNamespaceCollision}
				}
			}
		}
		return fmt.Errorf("parse app.toml Resource bindings: %w", err)
	}
	keys := make([]string, 0, len(parsed.Bindings))
	for binding := range parsed.Bindings {
		keys = append(keys, binding)
	}
	sort.Strings(keys)
	for _, binding := range keys {
		resourceName := parsed.Bindings[binding]
		if records.ResourceID(resourceName) == "" {
			return fmt.Errorf("version.create refused: binding %q must use an environment name and name a lowercase Resource", binding)
		}
		resource, err := workflow.InspectResource(root, resourceName)
		if errors.Is(err, records.ErrNotFound) {
			return &bindingRefusalError{binding: binding, resource: resourceName, app: appID, cause: errBindingResourceNotFound}
		}
		if err != nil {
			return fmt.Errorf("load Resource %q for binding %s: %w", resourceName, binding, err)
		}
		granted := false
		for _, grant := range resource.Grants {
			if grant == appID {
				granted = true
				break
			}
		}
		if !granted {
			return &bindingRefusalError{binding: binding, resource: resourceName, app: appID, cause: errBindingResourceNotGranted}
		}
	}
	return nil
}

func findVersionOperation(root, appID, sourceRequest, commit string) (records.OperationRequest, bool, error) {
	entries, err := os.ReadDir(filepath.Join(root, "operations"))
	if os.IsNotExist(err) {
		return records.OperationRequest{}, false, nil
	}
	if err != nil {
		return records.OperationRequest{}, false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		operation, err := records.LoadOperationRequest(root, entry.Name())
		if err != nil {
			return records.OperationRequest{}, false, err
		}
		if operation.Action == "version.create" && operation.App == appID &&
			operation.SourceRequest == sourceRequest && operation.Commit == commit {
			return operation, true, nil
		}
	}
	return records.OperationRequest{}, false, nil
}

func resumeVersionOperation(root, requestID string, operation records.OperationRequest) protocol.Response {
	if _, err := records.LoadOperationResult(root, operation.ID); err == nil {
		return protocol.NewResult(requestID, operationResult(operation.Action, operation.ID))
	} else if !errors.Is(err, records.ErrNotFound) {
		return failure(requestID, protocol.CodeProtocolViolation, "could not inspect operation result")
	}

	if err := launchOperation(operation.ID); err != nil {
		unit := operationUnit(operation.ID)
		if !systemdUnitActive(unit) {
			return failure(requestID, protocol.CodeProtocolViolation, "could not relaunch operation")
		}
	}
	return protocol.NewResult(requestID, operationResult(operation.Action, operation.ID))
}

func launchOperation(operationID string) error {
	return systemdRun("--unit="+operationUnit(operationID), "--property=KillMode=process", "/usr/local/bin/ship", "_operation-run", operationID)
}

func operationUnit(operationID string) string {
	return "ship-op-" + operationID + ".service"
}

func createOperation(root string, member records.Member, req protocol.Request, action, target, message string) protocol.Response {
	return createOperationRecord(root, member, req, action, protocol.VersionCreateArgs{Message: message}, target)
}

func createOperationRecord(root string, member records.Member, req protocol.Request, action string, args protocol.VersionCreateArgs, target ...string) protocol.Response {
	appID := records.AppID(req.App)
	if appID == "" {
		return failure(req.RequestID, protocol.CodeInvalidName, "invalid App name")
	}
	if _, err := records.LoadApp(root, req.App); err != nil {
		return failure(req.RequestID, protocol.CodeNotFound, "App not found")
	}
	request := records.OperationRequest{
		Schema: 1, Action: action, App: appID,
		Actor: member.ID, Sponsor: member.ID, CreatedAt: protocol.NewTimestamp(time.Now().UTC()),
		Message: args.Message,
	}
	opID, err := records.NewOperationID()
	if err != nil {
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not allocate operation")
	}
	if action == "version.create" {
		request.Commit = args.Commit
		request.SourceRequest = args.SourceRequest
	} else {
		if len(target) != 0 {
			request.Target = target[0]
		}
	}
	request.ID = opID
	if err := records.CreateOperationRequest(root, request); err != nil {
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not persist operation")
	}
	opDir := filepath.Join(root, "operations", opID)
	cleanup := func() { _ = os.RemoveAll(opDir) }
	// Containers must outlive the launching operation unit; conmon lives in the unit cgroup.
	if err := launchOperation(opID); err != nil {
		cleanup()
		return failure(req.RequestID, protocol.CodeProtocolViolation, "could not launch operation")
	}
	return protocol.NewResult(req.RequestID, operationResult(req.Action, opID))
}

func inspectApp(root, requestID string, a records.App) protocol.Response {
	result := protocol.AppInspectResult{AppRecordResult: protocol.AppRecordResult{ID: a.ID, Name: a.Name, CreatedAt: a.CreatedAt, Creator: a.Creator, Sponsor: a.Sponsor}, Current: protocol.AppInspectCurrent{}, Processes: []protocol.AppInspectProcess{}, Route: protocol.AppInspectRoute{}}
	current, err := records.ReadCurrent(root, a.ID)
	if errors.Is(err, records.ErrNotFound) {
		return protocol.NewResult(requestID, result)
	}
	if err != nil {
		return failure(requestID, protocol.CodeProtocolViolation, "could not inspect current deployment")
	}
	d, err := records.LoadDeployment(root, a.ID, current)
	if err != nil {
		return failure(requestID, protocol.CodeProtocolViolation, "could not inspect current Deployment")
	}
	v, err := records.LoadVersion(root, a.ID, d.Version)
	if err != nil {
		return failure(requestID, protocol.CodeProtocolViolation, "could not inspect current Version")
	}
	result.Current = protocol.AppInspectCurrent{Deployment: d.ID, Version: v.ID}
	if len(v.Routes) > 0 {
		result.Route = protocol.AppInspectRoute{Host: v.Routes[0].Host}
	}
	managed, err := runtime.FindManaged(a.ID)
	if err != nil {
		return failure(requestID, protocol.CodeProtocolViolation, "could not observe runtime")
	}
	for _, process := range v.Processes {
		projection := protocol.AppInspectProcess{Name: process.Name}
		for _, item := range managed {
			if item.Labels["ship.managed"] != "true" || item.Labels["ship.app"] != a.ID || item.Labels["ship.version"] != v.ID || item.Labels["ship.process"] != process.Name || item.Labels["ship.spec"] != v.SpecDigest {
				continue
			}
			name := item.ID
			if name == "" {
				name = item.Name
			}
			projection.Container = name
			projection.Running = item.Running
			if item.Running {
				port, portErr := runtime.ObservedPort(name, process.Port)
				if portErr == nil {
					projection.Port = port
				}
			}
			break
		}
		result.Processes = append(result.Processes, projection)
	}
	return protocol.NewResult(requestID, result)
}

func operationResult(action, operation string) any {
	switch action {
	case "version.create":
		return protocol.VersionCreateResult{Operation: operation}
	case "deploy":
		return protocol.DeployResult{Operation: operation}
	default:
		return protocol.RollbackResult{Operation: operation}
	}
}

func inspectOperation(root, requestID, operationID string) protocol.Response {
	request, err := records.LoadOperationRequest(root, operationID)
	if err != nil {
		return failure(requestID, protocol.CodeNotFound, "operation not found")
	}
	result, err := records.LoadOperationResult(root, operationID)
	if errors.Is(err, records.ErrNotFound) {
		return protocol.NewResult(requestID, protocol.OperationInspectResult{Operation: operationID, Action: request.Action, Active: true})
	}
	if err != nil {
		return failure(requestID, protocol.CodeProtocolViolation, "could not inspect operation")
	}
	resultError := (*protocol.Error)(nil)
	if result.Error != nil {
		resultError = &protocol.Error{Code: result.Error.Code, Message: result.Error.Message}
	}
	success := result.Success
	return protocol.NewResult(requestID, protocol.OperationInspectResult{
		Operation: operationID, Action: result.Action, Stage: result.Stage, Active: false,
		Success: &success, Error: resultError, VersionID: result.Payload.VersionID, DeploymentID: result.Payload.DeploymentID, ImageDigest: result.Payload.ImageDigest,
	})
}

func failure(requestID, code, message string) protocol.Response {
	return protocol.Response{Protocol: protocol.Version, RequestID: requestID, Error: &protocol.Error{Code: code, Message: message}}
}

func errorCode(err error) string {
	if e, ok := err.(*protocol.Error); ok {
		return e.Code
	}
	return protocol.CodeProtocolViolation
}

func safeError(err error) string {
	if e, ok := err.(*protocol.Error); ok {
		return e.Message
	}
	return "invalid request"
}

// Bootstrap creates the first owner and replaces Ship's product key file.
// It is an internal local command, intentionally outside gateway authority.
func Bootstrap(slug string, stdin io.Reader, stdout io.Writer) error {
	id := records.MemberID(slug)
	if id == "" {
		return errors.New("invalid member slug")
	}
	line, err := onePublicKeyLine(stdin)
	if err != nil {
		return err
	}
	typ, encoded, blob, err := parsePublicKey(line)
	if err != nil {
		return err
	}
	hash := sha256.Sum256(blob)
	fingerprint := "SHA256:" + base64.RawStdEncoding.EncodeToString(hash[:])
	root := storageRoot()
	m := records.Member{Schema: 1, ID: id, Name: slug, Role: "owner", CreatedAt: protocol.NewTimestamp(time.Now().UTC()), PublicKeyFingerprints: []string{fingerprint}}
	if err := records.CreateMember(root, m); err != nil {
		if errors.Is(err, records.ErrAlreadyExists) {
			return fmt.Errorf("member %s already exists", id)
		}
		return err
	}
	authorized := fmt.Sprintf("restrict,command=\"ship _gateway %s\" %s %s\n", id, typ, encoded)
	if err := records.WriteMutableRef(authorizedKeysFile, []byte(authorized)); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "member=%s fingerprint=%s\n", id, fingerprint)
	return err
}

func onePublicKeyLine(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, 16*1024+1))
	if err != nil || len(data) > 16*1024 {
		return nil, errors.New("invalid public key")
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	if len(data) == 0 || bytes.Contains(data, []byte("\n")) || bytes.Contains(data, []byte("\r")) {
		return nil, errors.New("invalid public key")
	}
	return data, nil
}

func parsePublicKey(line []byte) (string, string, []byte, error) {
	fields := strings.Fields(string(line))
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "ssh-") && !strings.HasPrefix(fields[0], "ecdsa-") {
		return "", "", nil, errors.New("invalid public key")
	}
	typ, encoded := fields[0], fields[1]
	blob, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		blob, err = base64.RawStdEncoding.DecodeString(encoded)
	}
	if err != nil || len(blob) < 4 {
		return "", "", nil, errors.New("invalid public key")
	}
	if (typ != "ssh-ed25519" && typ != "ssh-rsa") && !strings.HasPrefix(typ, "ecdsa-") {
		return "", "", nil, errors.New("invalid public key")
	}
	length := int(blob[0])<<24 | int(blob[1])<<16 | int(blob[2])<<8 | int(blob[3])
	if length != len(typ) || length < 1 || len(blob) < 4+length || string(blob[4:4+length]) != typ {
		return "", "", nil, errors.New("invalid public key")
	}
	return typ, encoded, blob, nil
}
