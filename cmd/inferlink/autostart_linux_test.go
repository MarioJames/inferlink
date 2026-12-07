package main

import (
	"bytes"
	"testing"
)

func TestConfirmAutostartRequiresConsent(t *testing.T) {
	for _, tt := range []struct {
		answer string
		want   bool
	}{
		{answer: "y\n", want: true},
		{answer: " YES \r\n", want: true},
		{answer: "\n"},
		{answer: "n\n"},
		{answer: "y"},
	} {
		t.Run(tt.answer, func(t *testing.T) {
			tty := bytes.NewBufferString(tt.answer)
			if got := confirmAutostart(tty, true); got != tt.want {
				t.Errorf("confirmAutostart(%q) = %t, want %t", tt.answer, got, tt.want)
			}
		})
	}
}
