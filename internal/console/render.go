package console

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// Color codes ported verbatim from the user's errors.go reference
// design (bold codes intentionally retained as written there).
const (
	colorCyan  = "\033[1;96m"
	colorBlue  = "\033[1;34m"
	colorSteel = "\033[1;38;5;67m"
	colorWhite = "\033[0;37m"
	reset      = "\033[0m"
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

// renderTree ports the reference render() architecture: a header line
// "× {label} – {msg}" followed by a chain whose elements are the
// non-empty cause (if any) then the correction (if any). All but the
// last chain element are prefixed "├─▶ ", the last "╰─▶ ". Deviation
// from the reference: when the chain is empty no chain line is printed
// (the reference would print an empty "╰─▶ " line).
func renderTree(w io.Writer, label, headline, cause, correction string, colored bool) {
	if strings.TrimSpace(headline) == "" {
		if label == "Error" {
			headline = "Missing error"
		} else {
			headline = "Missing warning"
		}
	}
	labelColor := colorBlue
	if label == "Warning" {
		labelColor = colorSteel
	}
	if colored {
		fmt.Fprintf(w, colorCyan+"× "+labelColor+label+" – "+colorWhite+headline+reset+"\n")
	} else {
		fmt.Fprintf(w, "× %s – %s\n", label, headline)
	}
	chain := make([]string, 0, 2)
	if strings.TrimSpace(cause) != "" {
		chain = append(chain, cause)
	}
	if strings.TrimSpace(correction) != "" {
		chain = append(chain, correction)
	}
	for i, elem := range chain {
		prefix := "╰─▶ "
		if i < len(chain)-1 {
			prefix = "├─▶ "
		}
		if colored {
			fmt.Fprintf(w, colorCyan+prefix+colorWhite+elem+reset+"\n")
		} else {
			fmt.Fprintf(w, "%s%s\n", prefix, elem)
		}
	}
}

func RenderErrorTree(w io.Writer, headline, cause, correction string, colored bool) {
	renderTree(w, "Error", headline, cause, correction, colored)
}

func RenderWarningTree(w io.Writer, headline, cause, correction string, colored bool) {
	renderTree(w, "Warning", headline, cause, correction, colored)
}
