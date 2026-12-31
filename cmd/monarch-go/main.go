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
		Name:    "monarch-go",
		Version: version,
		Usage:   "Go language integration for Monarch",
		Commands: []*cli.Command{
			{
				Name:    "generate",
				Aliases: []string{"g"},
				Usage:   "Generate a configuration file that declares dependencies",
				Arguments: []cli.Argument{
					&cli.StringArg{
						Name:     "generated-dir",
						Required: true,
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return errors.New("not implemented")
				},
			},
			{
				Name:    "verify",
				Aliases: []string{"v"},
				Usage:   "Verify dependency hashes against go.sum",
				Arguments: []cli.Argument{
					&cli.StringArg{
						Name:     "download-dir",
						Required: true,
					},
				},
				Action: func(ctx context.Context, cmd *cli.Command) error {
					return errors.New("not implemented")
				},
			},
		},
	})
}
