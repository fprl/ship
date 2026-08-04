package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/alecthomas/kong"
	"ship/internal/protocol"
)

type CLI struct {
	App       AppCommand       `cmd:"app"`
	Version   VersionCommand   `cmd:"version"`
	Deploy    DeployCommand    `cmd:"deploy"`
	Operation OperationCommand `cmd:"operation"`
}
type AppCommand struct {
	Create  AppCreateCommand  `cmd:"create"`
	Inspect AppInspectCommand `cmd:"inspect"`
}
type AppCreateCommand struct {
	Name string `arg:""`
}
type AppInspectCommand struct {
	Name string `arg:""`
	JSON bool   `help:"render JSON" name:"json"`
}
type VersionCommand struct {
	Create VersionCreateCommand `cmd:"create"`
}
type VersionCreateCommand struct{}
type DeployCommand struct {
	Version string `arg:"" optional:""`
}
type OperationCommand struct {
	Inspect OperationInspectCommand `cmd:"inspect"`
}
type OperationInspectCommand struct {
	Operation string `arg:""`
	JSON      bool   `name:"json"`
}

func Execute(args []string, in io.Reader, out, errOut io.Writer) error {
	if len(args) > 0 && args[0] == "_gateway" {
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("usage: ship _gateway <identity-id>")
		}
		return gateway(in, out)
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
	action, requestID, jsonOutput := commandInfo(&model, ctx.Command())
	response := protocol.NewNotImplemented(requestID, action)
	return render(out, response, jsonOutput)
}

func commandInfo(c *CLI, command string) (string, string, bool) {
	switch command {
	case "app create":
		return "app.create", c.App.Create.Name, false
	case "app inspect":
		return "app.inspect", c.App.Inspect.Name, c.App.Inspect.JSON
	case "version create":
		return "version.create", "version-create", false
	case "deploy":
		return "deploy", "deploy", false
	case "operation inspect":
		return "operation.inspect", c.Operation.Inspect.Operation, c.Operation.Inspect.JSON
	default:
		return "", "request", false
	}
}

func render(w io.Writer, response protocol.Response, jsonOutput bool) error {
	if jsonOutput {
		return protocol.EncodeResponse(w, response)
	}
	if response.Error != nil {
		_, err := fmt.Fprintf(w, "%s: %s\n", response.Error.Code, response.Error.Message)
		return err
	}
	_, err := fmt.Fprintf(w, "%s: %s\n", response.Result.Action, response.Result.Status)
	return err
}

func gateway(in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(in)
	if err != nil {
		return err
	}
	req, _, decodeErr := protocol.DecodeRequest(data)
	if decodeErr != nil {
		response := protocol.Response{Protocol: protocol.Version, RequestID: "unknown", OK: false}
		if e, ok := decodeErr.(*protocol.Error); ok {
			response.Error = e
		} else {
			response.Error = &protocol.Error{Code: protocol.CodeProtocolViolation, Message: "invalid request"}
		}
		return protocol.EncodeResponse(out, response)
	}
	return protocol.EncodeResponse(out, protocol.NewNotImplemented(req.RequestID, req.Action))
}

func Main() int { return run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr) }
func run(args []string, in io.Reader, out, errOut io.Writer) int {
	if err := Execute(args, in, out, errOut); err != nil {
		fmt.Fprintln(errOut, err)
		return 2
	}
	return 0
}
