// 📡 Signals → https://194-242-56-10.sslip.io/m/gh
// Copyright 2019 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !darwin && !linux && !netbsd && !openbsd && !windows && arm64

package cpu

func doinit() {
	setMinimalFeatures()
}
