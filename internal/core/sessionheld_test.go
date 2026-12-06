package core

import "testing"

func TestSessionHeld(t *testing.T) {
	s := &Service{}
	if s.SessionHeld("CV-1") {
		t.Fatal("nil TermLive must not hold")
	}
	s.TermLive = func(k string) bool { return k == "CV-1" }
	if !s.SessionHeld("CV-1") || s.SessionHeld("CV-2") {
		t.Fatal("hold must follow TermLive per key")
	}
}
