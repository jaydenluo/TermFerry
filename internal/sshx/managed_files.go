package sshx

import _ "embed"

//go:embed managed_files.py
var managedFileProgram string

//go:embed managed_release.py
var managedReleaseProgram string

func ManagedFileProgram() string {
	return readOnlyFileProgram + "\n" + managedFileProgram + "\n" + managedReleaseProgram + "\nrun_file_program(managed_main)\n"
}

func ManagedFileCommand() string {
	return filePythonCommand(ManagedFileProgram())
}
