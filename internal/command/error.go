package command

import (
	"context"

	"github.com/urfave/cli/v3"
)

// usageError is a wrapper around urfave/cli usage errors that enables the caller to distinguish
// between usage and non-usage errors for reporting purposes.
type usageError struct {
	err          error
	cmd          *cli.Command
	isSubcommand bool
}

func (e *usageError) Error() string {
	return e.err.Error()
}

func (e *usageError) Unwrap() error {
	return e.err
}

func setOnUsageError(cmd *cli.Command) {
	cmd.OnUsageError = func(ctx context.Context, cmd *cli.Command, err error, isSubcommand bool) error {
		return &usageError{
			err:          err,
			cmd:          cmd,
			isSubcommand: isSubcommand,
		}
	}
	for _, sub := range cmd.Commands {
		setOnUsageError(sub)
	}
}
