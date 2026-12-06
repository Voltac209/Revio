package greet

import "testing"

func TestHello(t *testing.T) {
	if got := Hello("Ana"); got != "Hello, Ana!" {
		t.Fatalf("Hello(Ana) = %q", got)
	}
}

func TestShout(t *testing.T) {
	if Shout("x") == "" {
		t.Fatal("empty")
	}
}
