//go:build linux

package executor

import "testing"

func TestV0101Issue44LinuxCyrillicKeysymMapping(t *testing.T) {
	if ks, ok := linuxTokenToKeysym("в"); !ok || ks != 'd' {
		t.Fatalf("linuxTokenToKeysym(в) = (0x%X, %v), want ('d', true)", ks, ok)
	}
	if ks, ok := linuxTokenToKeysym("ж"); !ok || ks != ';' {
		t.Fatalf("linuxTokenToKeysym(ж) = (0x%X, %v), want (';', true)", ks, ok)
	}
}
