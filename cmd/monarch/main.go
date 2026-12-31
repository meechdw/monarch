package main

import (
	"context"
	"errors"
	"os"

	"github.com/urfave/cli/v3"

	"github.com/meechdw/monarch/internal/command"
)

var version = "dev"

func main() {
	command.Run(context.Background(), command.OS{}, os.Args, os.Stderr, &cli.Command{
		Name:    "monarch",
		Version: version,
		Usage:   "A distributed build system for any codebase",
		Commands: []*cli.Command{
			{
				Name:    "run",
				Aliases: []string{"r"},
				Usage:   "Run tasks",
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return errors.New("not implemented")
				},
			},
		},
	})
}
