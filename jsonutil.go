package snowman

import "github.com/oversonv/snowman/internal/platform"

func marshalPythonJSON(value any) ([]byte, error) {
	return platform.MarshalPythonJSON(value)
}
