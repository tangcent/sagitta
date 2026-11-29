package main

import (
	"slices"
	"testing"
)

func TestLoopbackAddress(t *testing.T) {
	for _, tc := range []struct {
		network, addr string
		ok            bool
	}{
		{"tcp4", "127.0.0.1:47659", true},
		{"tcp4", "127.0.0.2:8080", true},
		{"tcp4", "[::1]:47659", false},
		{"tcp4", "127.0.0.1:0", false},
		{"tcp4", "127.0.0.1:65536", false},
		{"tcp4", "127.0.0.1:http", false},
		{"tcp4", "0.0.0.0:47659", false},
		{"tcp4", "localhost:47659", false},
		{"tcp4", "127.0.0.1", false},
		{"tcp", "[::1]:47660", true},
		{"tcp", "127.0.0.1:47660", true},
		{"tcp", "192.168.1.2:47660", false},
	} {
		if err := loopbackAddress(tc.network, tc.addr); (err == nil) != tc.ok {
			t.Errorf("loopbackAddress(%q, %q) = %v, want ok=%v", tc.network, tc.addr, err, tc.ok)
		}
	}
}

func TestServiceArgs(t *testing.T) {
	args, err := serviceArgs("config", "127.0.0.1:47659")
	if err != nil || len(args) != 0 {
		t.Fatalf("defaults: %v, %v", args, err)
	}
	args, err = serviceArgs("fake", "127.0.0.1:47700")
	if want := []string{"--model", "fake", "--web-listen", "127.0.0.1:47700"}; err != nil || !slices.Equal(args, want) {
		t.Fatalf("got %v, %v; want %v", args, err, want)
	}
	if _, err := serviceArgs("config", "[::1]:47700"); err == nil {
		t.Fatal("an IPv6 dashboard address was accepted")
	}
}
