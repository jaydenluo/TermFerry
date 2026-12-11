//go:build !linux

package main

func groupIdentity(string) string { return "" }
