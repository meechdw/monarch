package command

import (
	_ "embed"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/urfave/cli/v3"

	"github.com/meechdw/monarch/internal/color"
)

//go:embed templates/root.tmpl
var rootHelpTemplate string

//go:embed templates/command.tmpl
var commandHelpTemplate string

func setHelpTemplates(cmd *cli.Command) {
	cmd.CustomRootCommandHelpTemplate = rootHelpTemplate
	cmd.CustomHelpTemplate = commandHelpTemplate
	for _, sub := range cmd.Commands {
		setHelpTemplates(sub)
	}
}

func printHelp(w io.Writer, templ string, data any, customFuncs map[string]any) {
	if customFuncs == nil {
		customFuncs = map[string]any{}
	}

	cyan := func(s string) string {
		return color.Render(w, color.Cyan, s, color.Formatting{})
	}

	customFuncs["heading"] = func(s string) string {
		return color.Render(w, color.Green, s, color.Formatting{Bold: true})
	}
	customFuncs["cyan"] = cyan
	customFuncs["flags"] = func(flags []cli.Flag) string {
		return renderFlags(flags, cyan)
	}

	cli.DefaultPrintHelpCustom(w, templ, data, customFuncs)
}

func renderFlags(flags []cli.Flag, cyan func(string) string) string {
	type flagLine struct {
		plain  string
		styled string
		usage  string
	}

	lines := make([]flagLine, 0, len(flags))
	width := 0

	for _, f := range flags {
		plain, usage, _ := strings.Cut(f.String(), "\t")
		parts := strings.Split(plain, ", ")
		for i, part := range parts {
			parts[i] = cyan(part)
		}

		lines = append(lines, flagLine{
			plain:  plain,
			styled: strings.Join(parts, ", "),
			usage:  usage,
		})

		if w := utf8.RuneCountInString(plain); w > width {
			width = w
		}
	}

	var b strings.Builder
	for _, line := range lines {
		b.WriteString("\n   ")
		b.WriteString(line.styled)

		if line.usage != "" {
			b.WriteString(strings.Repeat(" ", width-utf8.RuneCountInString(line.plain)+2))
			b.WriteString(line.usage)
		}
	}

	return b.String()
}
