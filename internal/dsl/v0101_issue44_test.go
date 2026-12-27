package dsl

import "testing"

func TestV0101Issue44ValidKeyTokenCyrillic(t *testing.T) {
	for _, okTok := range []string{"в", "В", "й", "с", "a", "Z", "0", "enter", "control_left", "f12"} {
		if !validKeyToken(okTok) {
			t.Fatalf("validKeyToken(%q) = false, want true", okTok)
		}
	}
	for _, badTok := range []string{"", "привет", "в!", "a+b", "x y", "ω", "Ω"} {
		if validKeyToken(badTok) {
			t.Fatalf("validKeyToken(%q) = true, want false", badTok)
		}
	}
}
