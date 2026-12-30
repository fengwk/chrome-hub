package runtime

import "fmt"

// VNCStatus reports only process state. The viewer's WebSocket request is the
// first connection to x11vnc; a slow RFB greeting must not disable the profile.
func (pg *osProcessGroup) VNCStatus() (int, string) {
	if pg.vnc != nil {
		select {
		case <-pg.vnc.done:
			if pg.vnc.err != nil {
				return 0, fmt.Sprintf("x11vnc exited: %v", pg.vnc.err)
			}
			return 0, "x11vnc exited"
		default:
		}
	}
	return pg.vncPort, pg.vncError
}
