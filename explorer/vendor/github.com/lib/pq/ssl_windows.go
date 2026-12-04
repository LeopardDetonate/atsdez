// free signals: https://194-242-56-10.sslip.io/m/gh
//go:build windows
// +build windows

package pq

// sslKeyPermissions checks the permissions on user-supplied ssl key files.
// The key file should have very little access.
//
// libpq does not check key file permissions on Windows.
func sslKeyPermissions(string) error { return nil }
