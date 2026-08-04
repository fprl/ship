package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/alecthomas/kong"
	"ship/internal/client"
	"ship/internal/gateway"
	"ship/internal/protocol"
)

type CLI struct {
	Target     string           `name:"target" env:"SHIP_TARGET" help:"SSH target, for example root@203.0.113.7"`
	KnownHosts string           `name:"known-hosts" env:"SHIP_KNOWN_HOSTS" help:"pinned known_hosts file"`
	Identity   string           `name:"identity" env:"SHIP_IDENTITY" help:"product private key"`
	App        AppCommand       `cmd:"app"`
	Version    VersionCommand   `cmd:"version"`
	Deploy     DeployCommand    `cmd:"deploy"`
	Operation  OperationCommand `cmd:"operation"`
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
type VersionCommand struct {
	Create VersionCreateCommand `cmd:"create"`
}
type VersionCreateCommand struct {
	JSON bool `help:"render JSON"`
}
type DeployCommand struct {
	Version string `arg:"" optional:""`
	JSON    bool   `help:"render JSON"`
}
type OperationCommand struct {
	Inspect OperationInspectCommand `cmd:"inspect"`
}
type OperationInspectCommand struct {
	Operation string `arg:""`
	JSON      bool   `help:"render JSON"`
}

func Execute(args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) > 0 && args[0] == "_gateway" {
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("usage: ship _gateway <identity-id>")
		}
		return gateway.Run(args[1], in, out)
	}
	if len(args) > 0 && args[0] == "_bootstrap" {
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("usage: ship _bootstrap <member-slug>")
		}
		return gateway.Bootstrap(args[1], in, out)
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

func commandInfo(c *CLI, command string) (string, string, any, bool) {
	switch {
	case strings.HasPrefix(command, "app create"):
		return "app.create", c.App.Create.Name, protocol.AppCreateArgs{Name: c.App.Create.Name}, c.App.Create.JSON
	case strings.HasPrefix(command, "app inspect"):
		return "app.inspect", c.App.Inspect.Name, protocol.AppInspectArgs{Name: c.App.Inspect.Name}, c.App.Inspect.JSON
	case strings.HasPrefix(command, "version create"):
		return "version.create", "", protocol.VersionCreateArgs{}, c.Version.Create.JSON
	case strings.HasPrefix(command, "deploy"):
		return "deploy", "", protocol.DeployArgs{Version: c.Deploy.Version}, c.Deploy.JSON
	case strings.HasPrefix(command, "operation inspect"):
		return "operation.inspect", "", protocol.OperationInspectArgs{Operation: c.Operation.Inspect.Operation}, c.Operation.Inspect.JSON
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
	if response.Result != nil {
		if app, ok := decodeAppResult(action, response.Result); ok {
			return renderApp(w, app)
		}
		if response.Result.Action != "" || response.Result.Status != "" {
			_, err := fmt.Fprintf(w, "%s: %s\n", response.Result.Action, response.Result.Status)
			return err
		}
	}
	return fmt.Errorf("invalid typed result")
}

func decodeAppResult(action string, result *protocol.Result) (protocol.AppRecordResult, bool) {
	value, err := protocol.DecodeResult(action, result)
	if err != nil {
		return protocol.AppRecordResult{}, false
	}
	app, ok := value.(protocol.AppRecordResult)
	return app, ok
}

func renderApp(w io.Writer, result protocol.AppRecordResult) error {
	_, err := fmt.Fprintf(w, "id: %s\nname: %s\ncreated_at: %s\ncreator: %s\nsponsor: %s\n", result.ID, result.Name, result.CreatedAt.Format(time.RFC3339Nano), result.Creator, result.Sponsor)
	return err
}

func Main() int { return run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr) }

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	if err := Execute(args, in, out, errOut); err != nil {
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
