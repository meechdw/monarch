package color

import (
	"io"

	"github.com/muesli/termenv"
)

type Color string

const (
	Red     Color = "1"
	Green   Color = "2"
	Yellow  Color = "3"
	Blue    Color = "4"
	Magenta Color = "5"
	Cyan    Color = "6"
)

type Formatting struct {
	Bold      bool
	Italic    bool
	Underline bool
}

func Render(w io.Writer, c Color, s string, f Formatting) string {
	profile := termenv.NewOutput(w).EnvColorProfile()
	style := profile.String(s).Foreground(profile.Color(string(c)))
	if f.Bold {
		style = style.Bold()
	}
	if f.Italic {
		style = style.Italic()
	}
	if f.Underline {
		style = style.Underline()
	}
	return style.String()
}
