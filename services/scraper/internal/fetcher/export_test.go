package fetcher

import (
	"net"
	"net/http"
	"syscall"
)

// SetDialControl replaces the net.Dialer Control hook on f for external test packages.
func (f *Fetcher) SetDialControl(control func(network, address string, c syscall.RawConn) error) {
	transport := f.client.Transport.(*http.Transport)
	transport.DialContext = (&net.Dialer{
		Timeout:   defaultDialTimeout,
		KeepAlive: defaultDialKeepAlive,
		Control:   control,
	}).DialContext
}

// RejectNonPublicAddr exports rejectNonPublicAddr for external test packages.
func RejectNonPublicAddr(network, address string, c syscall.RawConn) error {
	return rejectNonPublicAddr(network, address, c)
}
