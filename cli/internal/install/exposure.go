package install

import (
	"fmt"
	"net"
	"strings"
)

// isLoopback: the bind reaches this machine only.
func isLoopback(bind string) bool {
	if bind == "localhost" {
		return true
	}
	ip := net.ParseIP(bind)
	return ip != nil && ip.IsLoopback()
}

// checkExposure fails closed: a set whose modules serve data with no login
// (unauthenticated_read in stack/modes.yml) is never published beyond this
// machine unless the person said so. Generic: it reads only the module marker.
func checkExposure(st *Stack, bind string, optIn bool) error {
	if optIn || isLoopback(bind) {
		return nil
	}
	var open []string
	for _, m := range st.Meta.Modules {
		if m.UnauthenticatedRead {
			open = append(open, m.Name)
		}
	}
	if len(open) == 0 {
		return nil
	}
	return &CodedError{ExitNotAllowed, fmt.Sprintf("refusing to bind %s: module(s) %s serve data (logs, metrics) to anyone who can reach the port, and this install has no login. "+
		"Use --bind 127.0.0.1, or pass --expose-unauthenticated if every device that can reach %s may read them", bind, strings.Join(open, ", "), bind)}
}
