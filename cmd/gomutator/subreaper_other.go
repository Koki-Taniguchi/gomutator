//go:build !linux

package main

func isSubreaper() bool { return false }
