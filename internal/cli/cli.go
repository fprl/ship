package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/alecthomas/kong"
	"ship/internal/client"
	"ship/internal/gateway"
	"ship/internal/protocol"
)

type CLI struct {
	Target     string            `name:"target" env:"SHIP_TARGET" help:"SSH target, for example root@203.0.113.7"`
	KnownHosts string            `name:"known-hosts" env:"SHIP_KNOWN_HOSTS" help:"pinned known_hosts file"`
	Identity   string            `name:"identity" env:"SHIP_IDENTITY" help:"product private key"`
	App        AppCommand        `cmd:"app"`
	Resource   ResourceCommand   `cmd:"resource"`
	Version    VersionCommand    `cmd:"version"`
	Deploy     DeployCommand     `cmd:"deploy"`
	Rollback   RollbackCommand   `cmd:"rollback"`
	Deployment DeploymentCommand `cmd:"deployment"`
	Operation  OperationCommand  `cmd:"operation"`
}

type AppCommand struct {
	Create  AppCreateCommand  `cmd:"create"`
	Inspect AppInspectCommand `cmd:"inspect"`
}
type AppCreateCommand struct {
	Name string `arg:""`
	JSON bool   `help:"render JSON"`
}
type AppInspectCommand struct {
	Name string `arg:""`
	JSON bool   `help:"render JSON"`
}
type ResourceCommand struct {
	Create  ResourceCreateCommand  `cmd:"create"`
	List    ResourceListCommand    `cmd:"list"`
	Inspect ResourceInspectCommand `cmd:"inspect"`
	Grant   ResourceGrantCommand   `cmd:"grant"`
	Revoke  ResourceRevokeCommand  `cmd:"revoke"`
	Remove  ResourceRemoveCommand  `cmd:"remove"`
}
type ResourceCreateCommand struct {
	Kind string `arg:""`
	Name string `arg:""`
	JSON bool   `help:"render JSON"`
}
type ResourceListCommand struct {
	JSON bool `help:"render JSON"`
}
type ResourceInspectCommand struct {
	Name string `arg:""`
	JSON bool   `help:"render JSON"`
}
type ResourceGrantCommand struct {
	Name string `arg:""`
	App  string `name:"app"`
	JSON bool   `help:"render JSON"`
}
type ResourceRevokeCommand struct {
	Name string `arg:""`
	App  string `name:"app"`
	JSON bool   `help:"render JSON"`
}
type ResourceRemoveCommand struct {
	Name string `arg:""`
	JSON bool   `help:"render JSON"`
}
type VersionCommand struct {
	Create  VersionCreateCommand  `cmd:"create"`
	List    VersionListCommand    `cmd:"list"`
	Inspect VersionInspectCommand `cmd:"inspect"`
}
type VersionCreateCommand struct {
	Message string `name:"message" short:"m" help:"version message"`
	JSON    bool   `help:"render JSON"`
}
type VersionListCommand struct {
	JSON bool `help:"render JSON"`
}
type VersionInspectCommand struct {
	Version string `arg:""`
	JSON    bool   `help:"render JSON"`
}
type DeploymentCommand struct {
	List DeploymentListCommand `cmd:"list"`
}
type DeploymentListCommand struct {
	JSON bool `help:"render JSON"`
}
type DeployCommand struct {
	Version string `arg:"" optional:""`
	JSON    bool   `help:"render JSON"`
}
type RollbackCommand struct {
	JSON bool `help:"render JSON"`
}
type OperationCommand struct {
	Inspect OperationInspectCommand `cmd:"inspect"`
}
type OperationInspectCommand struct {
	Operation string `arg:""`
	JSON      bool   `help:"render JSON"`
}

func Execute(args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) == 0 {
		args = []string{"deploy"}
	}
	if len(args) > 0 && args[0] == "_gateway" {
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("usage: ship _gateway <identity-id>")
		}
		// The forced command serves either the gateway protocol or one allowed
		// Git verb, decided by SSH_ORIGINAL_COMMAND. Refusals already explained
		// themselves on stderr.
		if err := gateway.RunForcedCommand(args[1], in, out, errOut); err != nil {
			if gateway.IsUnsupportedVerb(err) {
				return &silentError{code: 4}
			}
			return err
		}
		return nil
	}
	if len(args) > 0 && args[0] == "_pre-receive" {
		if len(args) != 1 {
			return fmt.Errorf("usage: ship _pre-receive")
		}
		if err := gateway.RunPreReceive(in, errOut); err != nil {
			if gateway.IsRefPolicyViolation(err) {
				return &silentError{code: 1}
			}
			return err
		}
		return nil
	}
	if len(args) > 0 && args[0] == "_bootstrap" {
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("usage: ship _bootstrap <member-slug>")
		}
		return gateway.Bootstrap(args[1], in, out)
	}
	if len(args) > 0 && args[0] == "_operation-run" {
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("usage: ship _operation-run <op-id>")
		}
		return gateway.RunOperation(args[1])
	}
	if len(args) > 0 && args[0] == "_reconcile" {
		if len(args) != 1 {
			return fmt.Errorf("usage: ship _reconcile")
		}
		return gateway.RunReconcile()
	}
	var model CLI
	parser, err := kong.New(&model, kong.Name("ship"), kong.Writers(errOut, errOut))
	if err != nil {
		return err
	}
	ctx, err := parser.Parse(args)
	if err != nil {
		return err
	}
	if err := ctx.Validate(); err != nil {
		return err
	}
	if strings.HasPrefix(ctx.Command(), "version create") {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		return client.RunVersionCreate(client.Config{Target: model.Target, KnownHosts: model.KnownHosts, Identity: model.Identity}, cwd, model.Version.Create.Message, model.Version.Create.JSON, out, errOut)
	}
	if strings.HasPrefix(ctx.Command(), "deploy") {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		return client.RunDeploy(client.Config{Target: model.Target, KnownHosts: model.KnownHosts, Identity: model.Identity}, cwd, model.Deploy.Version, "", model.Deploy.JSON, out, errOut)
	}
	if strings.HasPrefix(ctx.Command(), "rollback") {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		return client.RunRollback(client.Config{Target: model.Target, KnownHosts: model.KnownHosts, Identity: model.Identity}, cwd, model.Rollback.JSON, out, errOut)
	}
	if action, ok := historyCommand(&model, ctx.Command()); ok {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		version, jsonOutput := "", false
		switch action {
		case "version.list":
			jsonOutput = model.Version.List.JSON
		case "version.inspect":
			version, jsonOutput = model.Version.Inspect.Version, model.Version.Inspect.JSON
		case "deployment.list":
			jsonOutput = model.Deployment.List.JSON
		}
		result, _, transportErr := client.RunHistory(client.Config{Target: model.Target, KnownHosts: model.KnownHosts, Identity: model.Identity}, cwd, action, version)
		if result.Raw != nil {
			if err := render(out, result, jsonOutput, action); err != nil {
				return err
			}
		}
		return transportErr
	}
	if strings.HasPrefix(ctx.Command(), "resource ") {
		action, _, actionArgs, jsonOutput := commandInfo(&model, ctx.Command())
		result, transportErr := client.RunResource(client.Config{Target: model.Target, KnownHosts: model.KnownHosts, Identity: model.Identity}, action, actionArgs)
		if result.Raw != nil {
			if err := render(out, result, jsonOutput, action); err != nil {
				return err
			}
		}
		return transportErr
	}
	action, app, actionArgs, jsonOutput := commandInfo(&model, ctx.Command())
	req, err := client.NewRequest(action, app, actionArgs)
	if err != nil {
		return err
	}
	result, transportErr := client.Do(context.Background(), client.Config{Target: model.Target, KnownHosts: model.KnownHosts, Identity: model.Identity}, req)
	if result.Raw != nil {
		if err := render(out, result, jsonOutput, action); err != nil {
			return err
		}
	}
	return transportErr
}

func historyCommand(c *CLI, command string) (string, bool) {
	switch {
	case strings.HasPrefix(command, "version list"):
		return "version.list", true
	case strings.HasPrefix(command, "version inspect"):
		return "version.inspect", true
	case strings.HasPrefix(command, "deployment list"):
		return "deployment.list", true
	default:
		return "", false
	}
}

func commandInfo(c *CLI, command string) (string, string, any, bool) {
	switch {
	case strings.HasPrefix(command, "app create"):
		return "app.create", c.App.Create.Name, protocol.AppCreateArgs{Name: c.App.Create.Name}, c.App.Create.JSON
	case strings.HasPrefix(command, "app inspect"):
		return "app.inspect", c.App.Inspect.Name, protocol.AppInspectArgs{Name: c.App.Inspect.Name}, c.App.Inspect.JSON
	case strings.HasPrefix(command, "operation inspect"):
		return "operation.inspect", "", protocol.OperationInspectArgs{Operation: c.Operation.Inspect.Operation}, c.Operation.Inspect.JSON
	case strings.HasPrefix(command, "resource create"):
		return "resource.create", "", protocol.ResourceCreateArgs{Kind: c.Resource.Create.Kind, Name: c.Resource.Create.Name}, c.Resource.Create.JSON
	case strings.HasPrefix(command, "resource list"):
		return "resource.list", "", protocol.ResourceListArgs{}, c.Resource.List.JSON
	case strings.HasPrefix(command, "resource inspect"):
		return "resource.inspect", "", protocol.ResourceInspectArgs{Name: c.Resource.Inspect.Name}, c.Resource.Inspect.JSON
	case strings.HasPrefix(command, "resource grant"):
		return "resource.grant", "", protocol.ResourceGrantArgs{Name: c.Resource.Grant.Name, App: c.Resource.Grant.App}, c.Resource.Grant.JSON
	case strings.HasPrefix(command, "resource revoke"):
		return "resource.revoke", "", protocol.ResourceRevokeArgs{Name: c.Resource.Revoke.Name, App: c.Resource.Revoke.App}, c.Resource.Revoke.JSON
	case strings.HasPrefix(command, "resource remove"):
		return "resource.remove", "", protocol.ResourceRemoveArgs{Name: c.Resource.Remove.Name}, c.Resource.Remove.JSON
	default:
		return "", "", struct{}{}, false
	}
}

func render(w io.Writer, result client.Result, jsonOutput bool, action string) error {
	if jsonOutput {
		_, err := fmt.Fprintf(w, "%s\n", result.Raw)
		return err
	}
	response := result.Response
	if response.Error != nil {
		_, err := fmt.Fprintf(w, "%s: %s\n", response.Error.Code, response.Error.Message)
		return err
	}
	if len(response.Result) != 0 {
		if action == "app.create" {
			value, err := protocol.DecodeResult(action, response.Result)
			if err != nil {
				return err
			}
			return renderApp(w, value.(protocol.AppRecordResult))
		}
		if action == "app.inspect" {
			value, err := protocol.DecodeResult(action, response.Result)
			if err != nil {
				return err
			}
			return renderAppInspect(w, value.(protocol.AppInspectResult))
		}
		if action == "version.list" {
			value, err := protocol.DecodeResult(action, response.Result)
			if err != nil {
				return err
			}
			return renderVersionList(w, value.(protocol.VersionListResult))
		}
		if action == "version.inspect" {
			value, err := protocol.DecodeResult(action, response.Result)
			if err != nil {
				return err
			}
			return renderVersionInspect(w, value.(protocol.VersionInspectResult))
		}
		if action == "deployment.list" {
			value, err := protocol.DecodeResult(action, response.Result)
			if err != nil {
				return err
			}
			return renderDeploymentList(w, value.(protocol.DeploymentListResult))
		}
		if action == "operation.inspect" {
			value, err := protocol.DecodeResult(action, response.Result)
			if err != nil {
				return err
			}
			return renderOperation(w, value.(protocol.OperationInspectResult))
		}
		if strings.HasPrefix(action, "resource.") {
			return renderResource(w, action, response.Result)
		}
	}
	return fmt.Errorf("invalid typed result")
}

type resourceWire struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Kind   string            `json:"kind"`
	Policy map[string]string `json:"policy"`
	Grants []string          `json:"grants"`
}

type resourceListWire struct {
	Resources []resourceWire `json:"resources"`
}

func renderResource(w io.Writer, action string, raw []byte) error {
	if action == "resource.list" {
		var result resourceListWire
		if err := json.Unmarshal(raw, &result); err != nil {
			return fmt.Errorf("invalid resource.list result: %w", err)
		}
		return renderResourceList(w, result.Resources)
	}
	var result resourceWire
	if err := json.Unmarshal(raw, &result); err != nil {
		return fmt.Errorf("invalid %s result: %w", action, err)
	}
	if action == "resource.remove" && result.ID == "" && result.Name != "" {
		_, err := fmt.Fprintf(w, "removed: %s\n", result.Name)
		return err
	}
	if result.ID == "" || result.Name == "" || result.Kind == "" {
		return fmt.Errorf("invalid %s result", action)
	}
	return renderResourceInspect(w, result)
}

func renderResourceList(w io.Writer, resources []resourceWire) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(t, "ID\tNAME\tKIND\tGRANTS"); err != nil {
		return err
	}
	for _, resource := range resources {
		if _, err := fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", resource.ID, resource.Name, resource.Kind, strings.Join(resource.Grants, ",")); err != nil {
			return err
		}
	}
	return t.Flush()
}

func renderResourceInspect(w io.Writer, resource resourceWire) error {
	if _, err := fmt.Fprintf(w, "id: %s\nname: %s\nkind: %s\n", resource.ID, resource.Name, resource.Kind); err != nil {
		return err
	}
	keys := make([]string, 0, len(resource.Policy))
	for key := range resource.Policy {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := resource.Policy[key]
		if _, err := fmt.Fprintf(w, "policy: %s=%s\n", key, value); err != nil {
			return err
		}
	}
	for _, app := range resource.Grants {
		if _, err := fmt.Fprintf(w, "grant: %s\n", app); err != nil {
			return err
		}
	}
	return nil
}

func renderVersionList(w io.Writer, result protocol.VersionListResult) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(t, "ID\tCREATED AT\tACTOR\tMESSAGE\tIMAGE DIGEST\tSOURCE TREE")
	for _, v := range result.Versions {
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\n", v.ID, v.CreatedAt.Format(time.RFC3339Nano), v.Actor, v.Message, v.ImageDigest, v.SourceCommit)
	}
	return t.Flush()
}

func renderVersionInspect(w io.Writer, result protocol.VersionInspectResult) error {
	v := result.Version
	if _, err := fmt.Fprintf(w, "id: %s\napp: %s\ncreated_at: %s\nactor: %s\nsponsor: %s\nmessage: %s\nsource_commit: %s\nclient_version: %s\nimage_digest: %s\nspec_digest: %s\n", v.ID, v.App, v.CreatedAt.Format(time.RFC3339Nano), v.Actor, v.Sponsor, v.Message, v.SourceCommit, v.ClientVersion, v.ImageDigest, v.SpecDigest); err != nil {
		return err
	}
	for _, process := range v.Processes {
		if _, err := fmt.Fprintf(w, "process: name=%s command_form=%s port=%d\n", process.Name, process.CommandForm, process.Port); err != nil {
			return err
		}
	}
	for _, route := range v.Routes {
		if _, err := fmt.Fprintf(w, "route: %s host=%s path=%s process=%s\n", route.Name, route.Host, route.Path, route.Process); err != nil {
			return err
		}
	}
	return nil
}

func renderDeploymentList(w io.Writer, result protocol.DeploymentListResult) error {
	t := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(t, "ID\tVERSION\tPARENT\tACTOR\tCREATED AT\tREASON\tTRIGGER OPERATION")
	for _, d := range result.Deployments {
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d.ID, d.Version, d.Parent, d.Actor, d.CreatedAt.Format(time.RFC3339Nano), d.Reason, d.TriggerOperation)
	}
	return t.Flush()
}

func renderOperation(w io.Writer, result protocol.OperationInspectResult) error {
	if result.Active {
		_, err := fmt.Fprintf(w, "operation: %s\nstage: %s\n", result.Operation, result.Stage)
		return err
	}
	if result.Success != nil && *result.Success {
		if result.Stage == "retention_degraded" {
			_, err := fmt.Fprintf(w, "operation: %s\nsuccess: true\nversion: %s\nimage: %s\nwarning: retention degraded\n", result.Operation, result.VersionID, result.ImageDigest)
			return err
		}
		_, err := fmt.Fprintf(w, "operation: %s\nsuccess: true\nversion: %s\nimage: %s\n", result.Operation, result.VersionID, result.ImageDigest)
		return err
	}
	cause := "operation failed"
	if result.Error != nil {
		cause = result.Error.Error()
	}
	_, err := fmt.Fprintf(w, "operation: %s\nsuccess: false\nstage: %s\nerror: %s\n", result.Operation, result.Stage, cause)
	return err
}

func renderApp(w io.Writer, result protocol.AppRecordResult) error {
	_, err := fmt.Fprintf(w, "id: %s\nname: %s\ncreated_at: %s\ncreator: %s\nsponsor: %s\n", result.ID, result.Name, result.CreatedAt.Format(time.RFC3339Nano), result.Creator, result.Sponsor)
	return err
}

func renderAppInspect(w io.Writer, result protocol.AppInspectResult) error {
	if err := renderApp(w, result.AppRecordResult); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "current: deployment=%s version=%s\n", result.Current.Deployment, result.Current.Version); err != nil {
		return err
	}
	for _, process := range result.Processes {
		if _, err := fmt.Fprintf(w, "process: name=%s container=%s running=%t port=%d\n", process.Name, process.Container, process.Running, process.Port); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "route: host=%s\n", result.Route.Host)
	return err
}

func Main() int { return run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr) }

// silentError carries an exit code for paths that have already explained
// themselves on stderr, such as a denied Git verb or a rejected ref update
// (git relays the hook's own message to the client).
type silentError struct{ code int }

func (e *silentError) Error() string { return "" }

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	if err := Execute(args, in, out, errOut); err != nil {
		var silent *silentError
		if errors.As(err, &silent) {
			return silent.code
		}
		var rendered *client.AlreadyRenderedError
		if errors.As(err, &rendered) {
			return 1
		}
		var envelope *client.EnvelopeError
		if errors.As(err, &envelope) {
			return 1
		}
		fmt.Fprintln(errOut, err)
		var usage *client.UsageError
		if errors.As(err, &usage) || isParseError(err) {
			return 2
		}
		return 1
	}
	return 0
}

func isParseError(err error) bool {
	var connection *client.ConnectionError
	var envelope *client.EnvelopeError
	return err != nil && !errors.As(err, &connection) && !errors.As(err, &envelope)
}
