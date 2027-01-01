// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package plug

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	minFrame       = 1 + 1
	minReqFrame    = 1 + 1 + 4
	maxKeepBuf     = 64 * 1024
	flagCompressed = 1 << 7
)

type frameKind uint8

const (
	frameRequest frameKind = iota + 1
	frameResponse
	frameApplicationError
	frameProtocolError
	frameCancel
	framePipeline
)

type frame struct {
	kind      frameKind
	requestID uint64
	code      uint32
	payload   []byte
}

type payloadStats struct {
	size           int
	compressed     bool
	compressedSize int
}

// framer reads and writes frames for a connection.
// Reads must be serialized.
// Writes are safe for concurrent use.
type framer struct {
	r           io.Reader
	br          io.ByteReader
	w           io.Writer
	limits      Limits
	compress    bool
	compression frameCompression

	rbuf []byte

	mu   sync.Mutex
	werr error
	wbuf []byte
	cbuf []byte
}

func newFramer(w io.Writer, r io.Reader, limits Limits, compress bool) *framer {
	br, ok := r.(io.ByteReader)
	if !ok {
		br = &streamByteReader{
			r: r,
		}
	}
	return &framer{
		r:        r,
		br:       br,
		w:        w,
		limits:   limits,
		compress: compress,
		wbuf:     make([]byte, 0, 256),
	}
}

// close releases codecs and rejects further writes.
// The caller must stop reading and unblock writes first.
func (f *framer) close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.werr == nil {
		f.werr = io.ErrClosedPipe
	}
	f.compression.close()
}

type streamByteReader struct {
	r io.Reader
	b [1]byte
}

func (r *streamByteReader) ReadByte() (byte, error) {
	_, err := io.ReadFull(r.r, r.b[:])
	return r.b[0], err
}

func (f *framer) readFrame() (frame, error) {
	n, err := binary.ReadUvarint(f.br)
	if err != nil {
		return frame{}, fmt.Errorf("plug: read frame size: %w", err)
	}
	if n < minFrame {
		return frame{}, fmt.Errorf("plug: frame size %d is smaller than minimum %d", n, minFrame)
	}
	if n > uint64(f.limits.MaxFrameSize) {
		return frame{}, fmt.Errorf("plug: frame size %d exceeds maximum %d", n, f.limits.MaxFrameSize)
	}

	b, err := f.br.ReadByte()
	if err != nil {
		return frame{}, err
	}
	compressed := b&flagCompressed != 0
	if compressed && !f.compress {
		return frame{}, fmt.Errorf("plug: compressed frame was not negotiated")
	}
	kind := frameKind(b &^ flagCompressed)
	switch kind {
	case frameRequest, frameResponse, frameApplicationError, frameProtocolError, frameCancel, framePipeline:
	default:
		return frame{}, fmt.Errorf("plug: invalid frame kind %d", kind)
	}

	var rest []byte
	if compressed {
		// Only compressed input can be reused; decoded bytes may outlive f.
		f.rbuf = slices.Grow(f.rbuf[:0], int(n-1))[:int(n-1)]
		rest = f.rbuf
		defer func() {
			if cap(f.rbuf) > maxKeepBuf {
				f.rbuf = nil
			}
		}()
	} else {
		rest = make([]byte, int(n-1))
	}
	if _, err := io.ReadFull(f.r, rest); err != nil {
		return frame{}, err
	}

	id, idLen := binary.Uvarint(rest)
	if idLen == 0 {
		return frame{}, fmt.Errorf("plug: read frame request ID: %w", io.ErrUnexpectedEOF)
	}
	if idLen < 0 {
		return frame{}, fmt.Errorf("plug: read frame request ID: varint overflows 64 bits")
	}
	rest = rest[idLen:]

	v := frame{
		kind:      kind,
		requestID: id,
	}
	switch v.kind {
	case frameRequest, frameApplicationError:
		if len(rest) < 4 {
			return frame{}, io.ErrUnexpectedEOF
		}
		v.code = binary.LittleEndian.Uint32(rest)
		rest = rest[4:]
	case frameProtocolError:
		if len(rest) < 1 {
			return frame{}, io.ErrUnexpectedEOF
		}
		v.code = uint32(rest[0])
		rest = rest[1:]
	}

	if compressed {
		headerSize := n - uint64(len(rest))
		v.payload, err = f.compression.decompress(rest, uint64(f.limits.MaxFrameSize)-headerSize)
		if err != nil {
			return frame{}, err
		}
	} else {
		v.payload = rest
	}
	return v, nil
}

func (f *framer) writeFrame(v frame) (payloadStats, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.werr != nil {
		return payloadStats{
			size: len(v.payload),
		}, f.werr
	}

	return f.writeLocked(v)
}

func (f *framer) writeRequest(requestID uint64, methodID uint32, payload []byte) error {
	_, err := f.writeFrame(frame{
		kind:      frameRequest,
		requestID: requestID,
		code:      methodID,
		payload:   payload,
	})
	return err
}

func (f *framer) writeResponse(requestID uint64, payload []byte) error {
	_, err := f.writeFrame(frame{
		kind:      frameResponse,
		requestID: requestID,
		payload:   payload,
	})
	return err
}

func (f *framer) writeResult(requestID uint64, kind frameKind, code uint32, payload []byte) (payloadStats, error) {
	return f.writeFrame(frame{
		kind:      kind,
		requestID: requestID,
		code:      code,
		payload:   payload,
	})
}

func (f *framer) writeProtocolError(requestID uint64, code ErrorCode, message string) error {
	_, err := f.writeFrame(frame{
		kind:      frameProtocolError,
		requestID: requestID,
		code:      uint32(code),
		payload:   []byte(fitProtocolErrorMessage(requestID, f.limits.MaxFrameSize, message)),
	})
	return err
}

func (f *framer) writeCancel(requestID uint64) error {
	_, err := f.writeFrame(frame{
		kind:      frameCancel,
		requestID: requestID,
	})
	return err
}

func prepareFrameHeader(v frame, maxFrameSize uint32) (headerSize int, requestID [binary.MaxVarintLen64]byte, idLen int, err error) {
	var codeSize int
	switch v.kind {
	case frameRequest, frameApplicationError:
		codeSize = 4
	case frameProtocolError:
		if v.code > math.MaxUint8 {
			return 0, requestID, 0, fmt.Errorf("plug: protocol error code %d exceeds one byte", v.code)
		}
		codeSize = 1
	case frameResponse, frameCancel, framePipeline:
		if v.code != 0 {
			return 0, requestID, 0, fmt.Errorf("plug: frame kind %d has nonzero code %d", v.kind, v.code)
		}
	default:
		return 0, requestID, 0, fmt.Errorf("plug: invalid frame kind %d", v.kind)
	}

	idLen = binary.PutUvarint(requestID[:], v.requestID)
	headerSize = 1 + idLen + codeSize
	if logicalSize := uint64(headerSize) + uint64(len(v.payload)); logicalSize > uint64(maxFrameSize) {
		return 0, requestID, 0, fmt.Errorf("plug: frame size %d exceeds maximum %d", logicalSize, maxFrameSize)
	}
	return headerSize, requestID, idLen, nil
}

func checkFrameSize(v frame, maxFrameSize uint32) error {
	_, _, _, err := prepareFrameHeader(v, maxFrameSize)
	return err
}

func fitProtocolErrorMessage(requestID uint64, maxFrameSize uint32, message string) string {
	message = strings.ToValidUTF8(message, "")
	var buf [binary.MaxVarintLen64]byte
	headerSize := uint64(1 + binary.PutUvarint(buf[:], requestID) + 1)
	if headerSize >= uint64(maxFrameSize) {
		return ""
	}
	maxBytes := int(uint64(maxFrameSize) - headerSize)
	if len(message) <= maxBytes {
		return message
	}
	for maxBytes > 0 && !utf8.RuneStart(message[maxBytes]) {
		maxBytes--
	}
	return message[:maxBytes]
}

func (f *framer) writeLocked(v frame) (payloadStats, error) {
	stats := payloadStats{
		size: len(v.payload),
	}
	headerSize, requestID, requestIDSize, err := prepareFrameHeader(v, f.limits.MaxFrameSize)
	if err != nil {
		return stats, err
	}

	kind := byte(v.kind)
	payload := v.payload
	if f.compress {
		var err error
		f.cbuf, err = f.compression.compress(f.cbuf, payload)
		if err != nil {
			return stats, err
		}
		if len(f.cbuf) > 0 && len(f.cbuf) < len(payload) {
			kind |= flagCompressed
			payload = f.cbuf
			stats.compressed = true
			stats.compressedSize = len(payload)
		}
	}
	size := uint64(headerSize + len(payload))

	f.wbuf = f.wbuf[:0]
	defer func() {
		if cap(f.wbuf) > maxKeepBuf {
			f.wbuf = nil
		}
		if cap(f.cbuf) > maxKeepBuf {
			f.cbuf = nil
		}
	}()
	f.wbuf = binary.AppendUvarint(f.wbuf, size)
	f.wbuf = append(f.wbuf, kind)
	f.wbuf = append(f.wbuf, requestID[:requestIDSize]...)
	switch v.kind {
	case frameRequest, frameApplicationError:
		f.wbuf = binary.LittleEndian.AppendUint32(f.wbuf, v.code)
	case frameProtocolError:
		f.wbuf = append(f.wbuf, byte(v.code))
	}
	f.wbuf = append(f.wbuf, payload...)

	_, err = f.w.Write(f.wbuf)
	f.werr = err
	return stats, err
}
