//go:build netstat || debug

package netstat

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unsafe"
)

func parseProcEndpoint(value string, ipv6 bool, wildcardPort bool) (string, error) {
	return parseProcEndpointWithByteOrder(value, ipv6, wildcardPort, nativeByteOrder())
}

func parseProcEndpointWithByteOrder(value string, ipv6 bool, wildcardPort bool, byteOrder binary.ByteOrder) (string, error) {
	parts := strings.SplitN(value, ":", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("invalid endpoint %q", value)
	}

	addressBytes, err := hex.DecodeString(parts[0])
	if err != nil {
		return "", err
	}
	expectedLength := 4
	if ipv6 {
		expectedLength = 16
	}
	if len(addressBytes) != expectedLength {
		return "", fmt.Errorf("invalid address length %d", len(addressBytes))
	}

	// procfs writes each address as 32-bit words in the host's native byte
	// order. Convert each word to network byte order before constructing the IP.
	for wordStart := 0; wordStart < len(addressBytes); wordStart += 4 {
		word := byteOrder.Uint32(addressBytes[wordStart : wordStart+4])
		binary.BigEndian.PutUint32(addressBytes[wordStart:wordStart+4], word)
	}

	port, err := strconv.ParseUint(parts[1], 16, 16)
	if err != nil {
		return "", err
	}
	portString := strconv.FormatUint(port, 10)
	if wildcardPort && port == 0 {
		portString = "*"
	}

	host := net.IP(addressBytes).String()
	if ipv6 {
		return net.JoinHostPort(host, portString), nil
	}
	return host + ":" + portString, nil
}

func nativeByteOrder() binary.ByteOrder {
	value := uint16(0x0102)
	bytes := *(*[2]byte)(unsafe.Pointer(&value))
	if bytes[0] == 0x01 {
		return binary.BigEndian
	}
	return binary.LittleEndian
}
