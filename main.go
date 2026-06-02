package main

import (
	"os"

	"symphony/cmd"
)

func main() {
	if err := cmd.Execute(docsFS()); err != nil {
		os.Exit(1)
	}
}
