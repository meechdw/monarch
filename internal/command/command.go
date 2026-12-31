package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/meechdw/monarch/internal/color"
)

type Exiter interface {
	Exit(code int)
}

type OS struct{}

func (o OS) Exit(code int) {
	os.Exit(code)
}

func Run(ctx context.Context, exiter Exiter, args []string, stderr io.Writer, cmd *cli.Command) {
	cli.HelpPrinterCustom = printHelp
	setHelpTemplates(cmd)
	setOnUsageError(cmd)

	// Stop automatic error printing and os.Exit; let Run handle everything.
	cmd.ExitErrHandler = func(context.Context, *cli.Command, error) {}

	if err := cmd.Run(ctx, args); err != nil {
		if useErr, ok := errors.AsType[*usageError](err); ok {
			if useErr.isSubcommand {
				_ = cli.ShowSubcommandHelp(useErr.cmd)
			} else {
				_ = cli.ShowRootCommandHelp(useErr.cmd)
			}
			_, _ = fmt.Print("\n")
		}

		prefix := color.Render(stderr, color.Red, "error:", color.Formatting{Bold: true})
		_, _ = fmt.Fprintf(stderr, "%s %v\n", prefix, err)

		exiter.Exit(1)
	}
}
