//go:build !unix

package engine

func setUmask(int) func() { return func() {} }
