// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"
	"unicode/utf8"
)

const wireVersion byte = 1

const (
	helloHeaderSize = 6
	hashPrefixSize  = 16
	callHelloSize   = helloHeaderSize + 2*hashPrefixSize

	flagInspect  = 1 << 0
	flagStrict   = 1 << 1
	flagZstd     = 1 << 2
	flagPipeline = 1 << 3
)

var wireMagic = [4]byte{'P', 'L', 'U', 'G'}

type handshakeStatus uint8

const (
	statusOK handshakeStatus = iota
	statusBadVersion
	statusSchemaMismatch
	statusNoZstd
)

var (
	errNoZstd     = errors.New("plug: compression is unsupported")
	errNoPipeline = errors.New("plug: pipelines are unsupported")
)

type clientHello struct {
	version     byte
	inspect     bool
	strict      bool
	compression bool
	pipelines   bool
	family      [hashPrefixSize]byte
	fingerprint [hashPrefixSize]byte
}

func readClientHello(conn net.Conn) (clientHello, error) {
	var header [helloHeaderSize]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return clientHello{}, err
	}
	if [4]byte(header[:4]) != wireMagic {
		return clientHello{}, fmt.Errorf("plug: invalid wire magic %q", header[:4])
	}
	flags := header[5]
	if flags&^(flagInspect|flagStrict|flagZstd|flagPipeline) != 0 {
		return clientHello{}, fmt.Errorf("plug: unknown client handshake flags 0x%02x", flags)
	}
	result := clientHello{
		version:     header[4],
		inspect:     flags&flagInspect != 0,
		strict:      flags&flagStrict != 0,
		compression: flags&flagZstd != 0,
		pipelines:   flags&flagPipeline != 0,
	}
	if result.inspect {
		if result.strict || result.compression || result.pipelines {
			return clientHello{}, fmt.Errorf("plug: inspect handshake uses call-only flags")
		}
		return result, nil
	}

	var hashes [2 * hashPrefixSize]byte
	if _, err := io.ReadFull(conn, hashes[:]); err != nil {
		return clientHello{}, err
	}
	copy(result.family[:], hashes[:hashPrefixSize])
	copy(result.fingerprint[:], hashes[hashPrefixSize:])
	return result, nil
}

func writeInspectHello(conn net.Conn) error {
	_, err := conn.Write([]byte{'P', 'L', 'U', 'G', wireVersion, flagInspect})
	return err
}

func writeCallHello(conn net.Conn, strict, compression, pipelines bool, family, fingerprint [32]byte) error {
	var data [callHelloSize]byte
	copy(data[:4], wireMagic[:])
	data[4] = wireVersion
	if strict {
		data[5] |= flagStrict
	}
	if compression {
		data[5] |= flagZstd
	}
	if pipelines {
		data[5] |= flagPipeline
	}
	copy(data[helloHeaderSize:], family[:hashPrefixSize])
	copy(data[helloHeaderSize+hashPrefixSize:], fingerprint[:hashPrefixSize])
	_, err := conn.Write(data[:])
	return err
}

func writeServerHello(conn net.Conn, status handshakeStatus, schema *Schema, describe bool) error {
	if !describe {
		_, err := conn.Write([]byte{byte(status)})
		return err
	}
	data := make([]byte, 0, 1+1+32+32+binary.MaxVarintLen32+len(schema.Source))
	data = append(data, byte(status), wireVersion)
	data = append(data, schema.Family[:]...)
	data = append(data, schema.Fingerprint[:]...)
	data = binary.AppendUvarint(data, uint64(len(schema.Source)))
	data = append(data, schema.Source...)
	_, err := conn.Write(data)
	return err
}

func readServerStatus(conn net.Conn) (handshakeStatus, error) {
	var data [1]byte
	if _, err := io.ReadFull(conn, data[:]); err != nil {
		return 0, err
	}
	status := handshakeStatus(data[0])
	if status > statusNoZstd {
		return 0, fmt.Errorf("plug: unknown handshake status %d", status)
	}
	return status, nil
}

func readServerDescription(conn net.Conn) (RemoteSchema, error) {
	var data [1 + 32 + 32]byte
	if _, err := io.ReadFull(conn, data[:]); err != nil {
		return RemoteSchema{}, err
	}
	remote := RemoteSchema{
		Version: uint16(data[0]),
	}
	copy(remote.Family[:], data[1:33])
	copy(remote.Fingerprint[:], data[33:])
	source, err := readSchemaSource(conn)
	if err != nil {
		return RemoteSchema{}, err
	}
	remote.Source = source
	return remote, nil
}

func clientHandshake(ctx context.Context, conn net.Conn, schema *Schema, strict, compression, pipelines bool) (bool, bool, error) {
	wrapFlagErr := func(err error) error {
		if ctx.Err() != nil {
			return err
		}
		// An older peer closes the connection on unknown client hello flags.
		// Prefer falling back from pipelines first so compression stays active when supported.
		if pipelines {
			return errors.Join(errNoPipeline, err)
		}
		if compression {
			return errors.Join(errNoZstd, err)
		}
		return err
	}
	err := runConnIO(ctx, conn, func() error {
		if err := writeCallHello(conn, strict, compression, pipelines, schema.Family, schema.Fingerprint); err != nil {
			return wrapFlagErr(err)
		}
		status, err := readServerStatus(conn)
		if err != nil {
			return wrapFlagErr(err)
		}
		if status == statusOK {
			return nil
		}
		remote, err := readServerDescription(conn)
		if err != nil {
			return err
		}
		switch status {
		case statusBadVersion:
			return &VersionMismatchError{
				Local:  uint16(wireVersion),
				Remote: remote,
			}
		case statusSchemaMismatch:
			exact := remote.Family == schema.Family
			local := schema.Family
			if exact {
				local = schema.Fingerprint
			}
			return &SchemaMismatchError{
				Local:  local,
				Remote: remote,
				Exact:  exact,
			}
		case statusNoZstd:
			return errNoZstd
		default:
			return fmt.Errorf("plug: unknown handshake status %d", status)
		}
	})
	return compression && err == nil, pipelines && err == nil, err
}

func readStreamUvarint(r io.Reader) (uint64, error) {
	if br, ok := r.(io.ByteReader); ok {
		return binary.ReadUvarint(br)
	}
	return binary.ReadUvarint(&streamByteReader{r: r})
}

func readSchemaSource(conn net.Conn) (string, error) {
	size, err := readStreamUvarint(conn)
	if err != nil {
		return "", err
	}
	if size > uint64(DefaultMaxFrameSize) {
		return "", fmt.Errorf("plug: remote schema size %d exceeds maximum %d", size, DefaultMaxFrameSize)
	}
	source := make([]byte, int(size))
	if _, err := io.ReadFull(conn, source); err != nil {
		return "", err
	}
	if !utf8.Valid(source) {
		return "", fmt.Errorf("plug: remote schema is not UTF-8")
	}
	return string(source), nil
}

func runConnIO(ctx context.Context, conn net.Conn, run func() error) (err error) {
	fired := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(fired)
		conn.SetDeadline(time.Now())
	})
	defer func() {
		var resetErr error
		if !stop() {
			<-fired
			resetErr = conn.SetDeadline(time.Time{})
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = errors.Join(ctxErr, err, resetErr)
			return
		}
		err = errors.Join(err, resetErr)
	}()
	return run()
}
