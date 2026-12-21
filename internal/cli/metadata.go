package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	_ "embed"
)

//go:embed snowman.json
var embeddedMetadata []byte

type applicationMetadata struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Status  string `json:"status"`
	Data    string `json:"data"`
}

func loadMetadata() (applicationMetadata, error) {
	var metadata applicationMetadata
	if err := json.Unmarshal(embeddedMetadata, &metadata); err != nil {
		return metadata, fmt.Errorf("failed to parse embedded snowman.json: %w", err)
	}
	return metadata, nil
}

// versionColored reports whether writer is a color terminal; plain
// writers (pipes, NO_COLOR, buffers) get byte-identical plain text.
func versionColored(writer io.Writer) bool {
	f, ok := writer.(*os.File)
	return ok && terminalColorsEnabled(f)
}

func renderVersion(writer io.Writer) error {
	metadata, err := loadMetadata()
	if err != nil {
		return err
	}
	colored := versionColored(writer)
	if !colored {
		_, err = fmt.Fprintf(
			writer,
			"name: %s\nversion: %s\nstatus: %s\ndata: %s\n",
			metadata.Name,
			metadata.Version,
			metadata.Status,
			metadata.Data,
		)
		return err
	}
	_, err = fmt.Fprintf(
		writer,
		"%s %s\n%s %s\n%s %s\n%s %s\n",
		styleUsage("name:", colorUsageHeading, colored), styleUsage(metadata.Name, colorUsageBright, colored),
		styleUsage("version:", colorUsageHeading, colored), styleUsage(metadata.Version, colorUsageBright, colored),
		styleUsage("status:", colorUsageHeading, colored), styleUsage(metadata.Status, colorUsageBright, colored),
		styleUsage("data:", colorUsageHeading, colored), styleUsage(metadata.Data, colorUsageBright, colored),
	)
	return err
}

func renderLegacyVersion(writer io.Writer) error {
	metadata, err := loadMetadata()
	if err != nil {
		return err
	}
	colored := versionColored(writer)
	_, err = fmt.Fprintf(writer, "%s %s\n",
		styleUsage(metadata.Name, colorUsageBright, colored),
		styleUsage(metadata.Version, colorUsageGray, colored))
	return err
}
