//go:build component_duckdb || component_clickhouse

package main

import (
	"fmt"
	"os"

	"termferry/internal/dbcomponent"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(dbcomponent.Protocol)
		return
	}
	if dbcomponent.Serve(os.Stdin, os.Stdout, openDatabase) != nil {
		os.Exit(1)
	}
}
