package core

import (
	"bytes"
	"encoding/binary"
	"strconv"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// Per-direction compressed header state. No DATA payloads are retained.
type frameObserver struct {
	header     [9]byte
	used, left int
	frame      []byte
	block      []byte
	stream     uint32
	decoder    *hpack.Decoder
}

func (d *frameObserver) feed(b []byte, down bool, streams map[uint32]string, emit func(httpSummary)) bool {
	for len(b) > 0 {
		if d.used < 9 {
			n := copy(d.header[d.used:], b)
			d.used += n
			b = b[n:]
			if d.used < 9 {
				return true
			}
			d.left = int(binary.BigEndian.Uint32(d.header[:4]) >> 8)
			kind := http2.FrameType(d.header[3])
			if (d.stream != 0) != (kind == http2.FrameContinuation) || kind == http2.FramePushPromise {
				return false
			}
			if kind == http2.FrameHeaders || kind == http2.FrameContinuation || kind == http2.FrameRSTStream {
				if d.left > maxHTTPHeader {
					return false
				}
				d.frame = append(d.frame[:0], d.header[:]...)
			}
		}
		n := min(d.left, len(b))
		if len(d.frame) > 0 {
			d.frame = append(d.frame, b[:n]...)
		}
		b = b[n:]
		d.left -= n
		if d.left > 0 {
			return true
		}
		d.used = 0
		if len(d.frame) == 0 {
			continue
		}
		fr := http2.NewFramer(nil, bytes.NewReader(d.frame))
		// We enforce continuation order and stream identity across reads above.
		fr.AllowIllegalReads = true
		frame, err := fr.ReadFrame()
		d.frame = nil
		if err != nil {
			return false
		}
		id := frame.Header().StreamID
		if id == 0 {
			return false
		}
		if _, ok := frame.(*http2.RSTStreamFrame); ok {
			delete(streams, id)
			continue
		}
		hf, ok := frame.(interface {
			HeaderBlockFragment() []byte
			HeadersEnded() bool
		})
		if !ok || d.stream != 0 && d.stream != id {
			return false
		}
		d.stream = id
		part := hf.HeaderBlockFragment()
		if len(d.block)+len(part) > maxHTTPHeader {
			return false
		}
		d.block = append(d.block, part...)
		if !hf.HeadersEnded() {
			continue
		}
		d.stream = 0
		if !d.decode(id, down, streams, emit) {
			return false
		}
		d.block = nil
	}
	return true
}

func (d *frameObserver) decode(id uint32, down bool, streams map[uint32]string, emit func(httpSummary)) bool {
	if d.decoder == nil {
		d.decoder = hpack.NewDecoder(4096, nil)
		d.decoder.SetMaxStringLength(maxHTTPHeader)
	}
	m := httpSummary{id: id, length: -1}
	budget := maxHTTPHeader
	d.decoder.SetEmitFunc(func(f hpack.HeaderField) {
		budget -= len(f.Name) + len(f.Value) + 32
		if budget < 0 {
			return
		}
		switch f.Name {
		case ":method":
			m.method = f.Value
		case ":authority":
			m.domain = httpHost(f.Value)
		case ":path":
			m.path = activityTarget(f.Value)
		case ":status":
			m.status, _ = strconv.Atoi(f.Value)
		case "content-type":
			m.media = httpMedia(f.Value)
		case "content-length":
			if n, err := strconv.ParseUint(f.Value, 10, 63); err == nil {
				m.length = int64(n)
			}
		}
	})
	_, err := d.decoder.Write(d.block)
	d.decoder.SetEmitFunc(nil)
	if err != nil || d.decoder.Close() != nil || budget < 0 {
		return false
	}
	if down {
		domain, ok := streams[id]
		if !ok || m.status < 200 || m.status > 599 || m.method != "" {
			return true
		}
		m.domain = domain
		delete(streams, id)
	} else {
		if !httpMethods[m.method] {
			return true
		}
		if len(streams) >= 128 {
			return false
		}
		streams[id] = m.domain
	}
	emit(m)
	return true
}
