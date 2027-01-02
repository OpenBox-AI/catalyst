//go:build !darwin

package main

func platformCredentialKey() func() ([]byte, error) { return nil }

func platformStoreKey() func() ([]byte, error) { return nil }
