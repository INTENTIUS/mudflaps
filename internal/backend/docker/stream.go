package docker

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Stream identifiers in the header of a multiplexed stream frame.
const (
	streamStdin  = 0
	streamStdout = 1
	streamStderr = 2
)

// demux splits a multiplexed stream — the format the daemon uses for a
// container's output when no TTY is allocated — into stdout and stderr. Each
// frame is an 8-byte header (stream id, three zero bytes, big-endian payload
// size) followed by the payload.
func demux(r io.Reader) (stdout, stderr []byte, err error) {
	var out, errOut bytes.Buffer
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return out.Bytes(), errOut.Bytes(), nil
			}
			return out.Bytes(), errOut.Bytes(), fmt.Errorf("docker stream header: %w", err)
		}
		size := int64(binary.BigEndian.Uint32(hdr[4:]))
		var dst io.Writer
		switch hdr[0] {
		case streamStdout:
			dst = &out
		case streamStderr:
			dst = &errOut
		case streamStdin:
			dst = io.Discard
		default:
			return out.Bytes(), errOut.Bytes(), fmt.Errorf("docker stream: unknown stream %d", hdr[0])
		}
		if _, err := io.CopyN(dst, r, size); err != nil {
			return out.Bytes(), errOut.Bytes(), fmt.Errorf("docker stream payload: %w", err)
		}
	}
}
