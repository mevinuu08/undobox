//go:build !linux

package main

func evict(string) bool { return false }
