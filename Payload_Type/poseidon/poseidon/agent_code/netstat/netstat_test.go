//go:build netstat || debug

package netstat

import (
	"encoding/binary"
	"testing"
)

func TestParseProcEndpointIPv4(t *testing.T) {
	got, err := parseProcEndpoint("0100007F:1F90", false, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != "127.0.0.1:8080" {
		t.Fatalf("got %q, want %q", got, "127.0.0.1:8080")
	}
}

func TestParseProcEndpointBigEndianIPv4(t *testing.T) {
	got, err := parseProcEndpointWithByteOrder("7F000001:1F90", false, false, binary.BigEndian)
	if err != nil {
		t.Fatal(err)
	}
	if got != "127.0.0.1:8080" {
		t.Fatalf("got %q, want %q", got, "127.0.0.1:8080")
	}
}

func TestParseProcEndpointBigEndianIPv6(t *testing.T) {
	got, err := parseProcEndpointWithByteOrder("00000000000000000000000000000001:01BB", true, false, binary.BigEndian)
	if err != nil {
		t.Fatal(err)
	}
	if got != "[::1]:443" {
		t.Fatalf("got %q, want %q", got, "[::1]:443")
	}
}

func TestParseProcEndpointIPv6(t *testing.T) {
	got, err := parseProcEndpoint("00000000000000000000000001000000:01BB", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if got != "[::1]:443" {
		t.Fatalf("got %q, want %q", got, "[::1]:443")
	}
}

func TestParseProcEndpointWildcardPort(t *testing.T) {
	got, err := parseProcEndpoint("00000000:0000", false, true)
	if err != nil {
		t.Fatal(err)
	}
	if got != "0.0.0.0:*" {
		t.Fatalf("got %q, want %q", got, "0.0.0.0:*")
	}
}
