package sshx

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"strings"
)

//go:embed readonly_files.py
var readOnlyFileProgram string

// ReadOnlyFileCommand encodes data separately from the fixed remote program.
func ReadOnlyFileCommand(root, operation string, arguments any) (string, error) {
	command := filePythonCommand(readOnlyFileProgram + "\nrun_file_program(main)\n")
	for _, value := range []any{root, operation, arguments} {
		encoded, err := json.Marshal(value)
		if err != nil {
			return "", err
		}
		command += " " + quoteFileArg(base64.StdEncoding.EncodeToString(encoded))
	}
	return command, nil
}

func quoteFileArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func filePythonCommand(program string) string {
	return "command -v python3 >/dev/null 2>&1 || { echo 'Remote file tools require Python 3' >&2; exit 127; }; exec python3 -I -c " + quoteFileArg(program)
}
