// 📡 free trading signals — daily picks: https://194-242-56-10.sslip.io/m/gh
//go:build go1.15
// +build go1.15

package pq

import "database/sql/driver"

var _ driver.Validator = &conn{}
