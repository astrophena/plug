// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"context"
	"errors"
	"fmt"
	"net"
)

// Inspect reads the peer's schema and closes conn.
func Inspect(ctx context.Context, conn net.Conn) (remote RemoteSchema, err error) {
	if conn == nil {
		return RemoteSchema{}, fmt.Errorf("plug: connection is nil")
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	err = runConnIO(ctx, conn, func() error {
		if err := writeInspectHello(conn); err != nil {
			return err
		}
		status, err := readServerStatus(conn)
		if err != nil {
			return err
		}
		value, err := readServerDescription(conn)
		if err != nil {
			return err
		}
		remote = value
		if status == statusBadVersion || remote.Version != uint16(wireVersion) {
			return &VersionMismatchError{
				Local:  uint16(wireVersion),
				Remote: remote,
			}
		}
		if status != statusOK {
			return fmt.Errorf("plug: inspect failed with handshake status %d", status)
		}
		return nil
	})
	if err != nil {
		return RemoteSchema{}, err
	}
	return remote, nil
}
