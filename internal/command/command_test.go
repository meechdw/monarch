package command

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/urfave/cli/v3"

	"github.com/meechdw/monarch/internal/color"
)

type fakeExiter struct {
	code int
}

func (e *fakeExiter) Exit(code int) {
	e.code = code
}

func TestRun(t *testing.T) {
	t.Run("executes the command", func(t *testing.T) {
		exiter := fakeExiter{}
		var stderr bytes.Buffer

		Run(t.Context(), &exiter, []string{"test"}, &stderr, &cli.Command{
			Name: "test",
			Action: func(ctx context.Context, c *cli.Command) error {
				return nil
			},
		})

		assert.Zero(t, exiter.code)
		assert.Zero(t, stderr)
	})

	t.Run("correctly formats usage errors", func(t *testing.T) {
		exiter := fakeExiter{}
		var stderr bytes.Buffer

		Run(t.Context(), &exiter, []string{"test", "--case"}, &stderr, &cli.Command{
			Name:   "test",
			Usage:  "A test application",
			Writer: &stderr,
			Action: func(ctx context.Context, c *cli.Command) error {
				return nil
			},
		})

		assert.Equal(t, 1, exiter.code)
		assert.HasPrefix(t, stderr.String(), "A test application")
	})

	t.Run("correctly formats non-usage errors", func(t *testing.T) {
		exiter := fakeExiter{}
		var stderr bytes.Buffer

		Run(t.Context(), &exiter, []string{"test"}, &stderr, &cli.Command{
			Name:   "test",
			Usage:  "A test application",
			Writer: &stderr,
			Action: func(ctx context.Context, c *cli.Command) error {
				return errors.New("test error")
			},
		})

		assert.Equal(t, 1, exiter.code)
		prefix := color.Render(&stderr, color.Red, "error:", color.Formatting{Bold: true})
		assert.HasPrefix(t, stderr.String(), prefix)
	})
}
