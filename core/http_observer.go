package core

import (
	"bufio"
	"bytes"
	"net"
	"net/http"
	"strconv"
	"strings"

	"golang.org/x/net/http2"
)

const maxHTTPHeader = 16 << 10

// The two directions share request order for HTTP/1, but never HPACK state.
type httpObserver struct {
	prefix             []byte
	version            string
	request, response  httpDirection
	pending            []httpRequestRef
	sequence, answered uint32
	streams            map[uint32]string
	stopped            bool
}
type httpRequestRef struct{ method, domain string }
type httpDirection struct {
	header []byte
	skip   int64
	chunk  string
	h2     *frameObserver
}
type httpSummary struct {
	id                          uint32
	method, path, domain, media string
	status                      int
	length                      int64
}

func (m httpSummary) detail() string {
	if m.method != "" {
		return strings.TrimSpace(m.method + " " + m.path)
	}
	return strings.TrimSpace(strconv.Itoa(m.status) + " " + m.media)
}
func httpHost(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if safeHost.MatchString(host) {
		return strings.ToLower(host)
	}
	return ""
}
func httpMedia(value string) string {
	media, _, _ := strings.Cut(value, ";")
	media = strings.TrimSpace(media)
	if len(media) <= 96 && safeMedia.MatchString(media) {
		return media
	}
	return ""
}

// observe never reads from a socket. Ordinary activity retains only the first
// transaction. Manual diagnostics can continue across keep-alive exchanges.
func (p *activityProbe) observe(data []byte, down bool) {
	if p == nil || len(data) == 0 || p.owner != nil && p.owner.stopped.Load() {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	if p.parser == nil {
		if down {
			return
		}
		if data[0] < 'A' || data[0] > 'Z' {
			p.finished = true
			return
		}
		p.parser = &httpObserver{}
	}
	h := p.parser
	h.feed(data, down, func(m httpSummary) {
		if m.method != "" && p.first == 0 {
			p.first = m.id
			p.fields.Method, p.fields.Target, p.fields.Domain = m.method, m.path, m.domain
			p.fields.Protocol = h.version
		} else if m.id == p.first && m.status >= 200 {
			p.fields.Status, p.fields.Media = m.status, m.media
			h.stopped = true
		}
	})
	if h.stopped {
		p.finished = true
		p.parser = nil
	}
}

func (h *httpObserver) feed(b []byte, down bool, emit func(httpSummary)) {
	if h.stopped || len(b) == 0 {
		return
	}
	if h.version == "" {
		if down {
			return
		}
		// Only commit to HTTP/2 after the full client preface, even if split.
		if len(h.prefix) == 0 && (b[0] < 'A' || b[0] > 'Z') {
			h.stopped = true
			return
		}
		n := min(len(b), len(http2.ClientPreface)-len(h.prefix))
		h.prefix = append(h.prefix, b[:n]...)
		b = b[n:]
		if bytes.HasPrefix([]byte(http2.ClientPreface), h.prefix) {
			if len(h.prefix) < len(http2.ClientPreface) {
				return
			}
			h.version = "HTTP/2"
			h.streams = make(map[uint32]string)
		} else {
			h.version = "pending"
			if !h.http1(&h.request, h.prefix, false, emit) {
				h.stopped = true
			}
		}
		h.prefix = nil
	}
	if h.stopped {
		return
	}
	d := &h.request
	if down {
		d = &h.response
	}
	if h.version == "HTTP/2" {
		if d.h2 == nil {
			d.h2 = &frameObserver{}
		}
		if !d.h2.feed(b, down, h.streams, emit) {
			h.stopped = true
		}
	} else if !h.http1(d, b, down, emit) {
		h.stopped = true
	}
	if h.stopped {
		h.request = httpDirection{}
		h.response = httpDirection{}
		h.streams = nil
		h.pending = nil
	}
}

// Only headers and chunk framing are copied. Skip bodies by length, and stop
// at an upgrade, ambiguous framing or an unbounded close-delimited response.
func (h *httpObserver) http1(d *httpDirection, b []byte, down bool, emit func(httpSummary)) bool {
	for len(b) > 0 && !h.stopped {
		if d.skip > 0 {
			n := min(int64(len(b)), d.skip)
			d.skip -= n
			b = b[n:]
			continue
		}
		n := bytes.IndexByte(b, '\n') + 1
		if n == 0 {
			n = len(b)
		}
		if len(d.header)+n > maxHTTPHeader {
			return false
		}
		d.header = append(d.header, b[:n]...)
		b = b[n:]
		if d.header[len(d.header)-1] != '\n' {
			continue
		}
		if !bytes.HasSuffix(d.header, []byte("\r\n")) {
			return false
		}
		if d.chunk != "" {
			line := string(d.header[:len(d.header)-2])
			d.header = nil
			switch d.chunk {
			case "size":
				raw, _, _ := strings.Cut(line, ";")
				size, err := strconv.ParseUint(raw, 16, 63)
				if err != nil {
					return false
				}
				if size == 0 {
					d.chunk = "trailers"
				} else {
					d.skip = int64(size)
					d.chunk = "end"
				}
			case "end":
				if line != "" {
					return false
				}
				d.chunk = "size"
			case "trailers":
				if line == "" {
					d.chunk = ""
				} else if !strings.Contains(line, ":") {
					return false
				}
			}
			continue
		}
		if !bytes.HasSuffix(d.header, []byte("\r\n\r\n")) {
			continue
		}
		reader := bufio.NewReader(bytes.NewReader(d.header))
		d.header = nil
		var m httpSummary
		var chunked bool
		var bodySize int64
		if !down {
			req, err := http.ReadRequest(reader)
			if err != nil || !httpMethods[req.Method] || req.ProtoMajor != 1 || req.ProtoMinor > 1 || len(h.pending) >= 64 {
				return false
			}
			h.version = req.Proto
			h.sequence++
			h.pending = append(h.pending, httpRequestRef{req.Method, httpHost(req.Host)})
			m = httpSummary{id: h.sequence, method: req.Method, path: activityTarget(req.RequestURI), domain: httpHost(req.Host), length: req.ContentLength}
			bodySize = req.ContentLength
			if req.Header.Get("Content-Length") == "" {
				m.length = -1
			}
			chunked = len(req.TransferEncoding) > 0
		} else {
			if len(h.pending) == 0 {
				return false
			}
			res, err := http.ReadResponse(reader, &http.Request{Method: h.pending[0].method})
			if err != nil || res.ProtoMajor != 1 || res.ProtoMinor > 1 {
				return false
			}
			m = httpSummary{id: h.answered + 1, status: res.StatusCode, media: httpMedia(res.Header.Get("Content-Type")), length: res.ContentLength}
			if m.status == 101 {
				return false
			}
			if m.status < 200 {
				continue
			}
			chunked = len(res.TransferEncoding) > 0
			m.domain = h.pending[0].domain
			bodySize = res.ContentLength
			if res.Header.Get("Content-Length") == "" {
				m.length = -1
			}
			if h.pending[0].method == "HEAD" || m.status == 204 || m.status == 304 {
				chunked = false
				bodySize = 0
			}
			h.answered++
			h.pending = h.pending[1:]
		}
		emit(m)
		if chunked {
			d.chunk = "size"
		} else if bodySize < 0 {
			return false
		} else {
			d.skip = bodySize
		}
	}
	return true
}
