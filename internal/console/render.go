package console

import (
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	colorHeading = "38;2;138;178;204"
	colorCyan    = "96"
	colorBright  = "97"
	reset        = "\033[0m"
)

var noColor bool

func SetNoColor(disabled bool) {
	noColor = disabled
}

func ColorsEnabled(file *os.File) bool {
	if file == nil || noColor || os.Getenv("NO_COLOR") != "" {
		return false
	}
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func styled(value, color string, colored bool) string {
	if !colored {
		return value
	}
	return fmt.Sprintf("\033[%sm%s%s", color, value, reset)
}

func renderTree(w io.Writer, kind, headline, cause, correction, labelColor string, colored bool) {
	if strings.TrimSpace(headline) == "" {
		if kind == "Error" {
			headline = "Missing error"
		} else {
			headline = "Missing warning"
		}
	}
	fmt.Fprintf(w, "%s %s\n", styled(kind+":", labelColor, colored), styled(headline, colorBright, colored))
	if strings.TrimSpace(cause) != "" {
		fmt.Fprintf(w, "  %s %s\n", styled("Cause:", labelColor, colored), styled(cause, colorBright, colored))
	}
	if strings.TrimSpace(correction) != "" {
		fmt.Fprintf(w, "    %s %s\n", styled("Correction:", labelColor, colored), styled(correction, colorBright, colored))
	}
}

func RenderErrorTree(w io.Writer, headline, cause, correction string, colored bool) {
	renderTree(w, "Error", headline, cause, correction, colorHeading, colored)
}

func RenderWarningTree(w io.Writer, headline, cause, correction string, colored bool) {
	renderTree(w, "Warning", headline, cause, correction, colorCyan, colored)
}
