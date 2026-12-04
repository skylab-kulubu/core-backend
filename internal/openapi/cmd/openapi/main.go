// Command openapi writes internal/openapi/openapi.json from swag's output
// (`make docs`): openapi <swagger.json> <openapi.json>.
package main

import (
	"fmt"
	"os"

	"github.com/skylab-kulubu/core-backend/internal/openapi"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: openapi <swagger.json> <openapi.json>")
		os.Exit(2)
	}
	swag, err := os.ReadFile(os.Args[1])
	if err == nil {
		var document []byte
		if document, err = openapi.Build(swag); err == nil {
			err = os.WriteFile(os.Args[2], document, 0o644)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapi:", err)
		os.Exit(1)
	}
}
