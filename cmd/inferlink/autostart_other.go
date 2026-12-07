//go:build !linux

package main

import (
	"context"
	"io"
)

func offerAutostart(context.Context, string, string, io.Writer, io.Writer) error {
	return nil
}
