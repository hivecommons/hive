package proxy

import "net"

const tlsClientHelloMaxSize = 4096

// tlsRecordHeaderLen is the size of the TLS record header: content type(1) +
// version(2) + length(2).
const tlsRecordHeaderLen = 5

// readClientHelloRecord reads the complete first TLS record (the ClientHello)
// off conn, starting from the already-peeked bytes, and returns the full record
// so the caller can both extract the SNI and replay it verbatim into tls.Server.
//
// The prior implementation did a SINGLE conn.Read after the 1-byte peek and
// assumed it captured the whole ClientHello. TCP makes no such guarantee: when
// the ClientHello arrives split across segments, that single read returns only a
// prefix. extractSNI then parses a truncated ClientHello, fails to find the SNI,
// falls back to the wrong host, and the forged cert no longer matches what the
// agent asked for — so the agent-side TLS handshake fails deterministically
// (observed as "bad certificate" or "bad record MAC"), blocking every Copilot
// agent from authenticating.
//
// This reassembles the record using the record-layer length field, reading in a
// loop until the whole ClientHello record is buffered (or the buffer cap /
// deadline is hit), so both SNI extraction and the replay always see an intact
// ClientHello regardless of how TCP fragments the client's bytes. The caller
// sets/clears the read deadline around this call.
func readClientHelloRecord(conn net.Conn, peeked []byte) ([]byte, error) {
	buf := make([]byte, tlsClientHelloMaxSize)
	n := copy(buf, peeked)

	// First, ensure we have at least the record header so we know the record's
	// declared length.
	for n < tlsRecordHeaderLen {
		r, err := conn.Read(buf[n:])
		n += r
		if err != nil {
			if n == 0 {
				return nil, err
			}
			// Return what we have; extractSNI degrades gracefully on a short read.
			return buf[:n], nil
		}
	}

	// record length is bytes 3..4 (big-endian); total record size adds the header.
	recordLen := int(buf[3])<<8 | int(buf[4])
	need := tlsRecordHeaderLen + recordLen
	if need > len(buf) {
		// ClientHello larger than our cap: read to fill the buffer. The remainder
		// (and subsequent records) are served to tls.Server via prefixConn+conn,
		// so the handshake still completes; we only need enough here for SNI.
		need = len(buf)
	}

	for n < need {
		r, err := conn.Read(buf[n:])
		n += r
		if err != nil {
			if n == 0 {
				return nil, err
			}
			return buf[:n], nil
		}
	}
	return buf[:n], nil
}

// extractSNI reads the SNI hostname from a TLS ClientHello message.
func extractSNI(data []byte) string {
	if len(data) < 5 {
		return ""
	}
	// TLS record: type(1) + version(2) + length(2) + handshake
	recordLen := int(data[3])<<8 | int(data[4])
	if len(data) < 5+recordLen {
		// Partial read — use what we have
		recordLen = len(data) - 5
	}
	handshake := data[5 : 5+recordLen]
	if len(handshake) < 4 {
		return ""
	}
	// Handshake: type(1) + length(3) + ClientHello
	hsLen := int(handshake[1])<<16 | int(handshake[2])<<8 | int(handshake[3])
	if len(handshake) < 4+hsLen {
		hsLen = len(handshake) - 4
	}
	ch := handshake[4 : 4+hsLen]
	if len(ch) < 34 {
		return ""
	}
	// Skip: version(2) + random(32)
	pos := 34
	// Session ID
	if pos >= len(ch) {
		return ""
	}
	sessLen := int(ch[pos])
	pos += 1 + sessLen
	// Cipher suites
	if pos+2 > len(ch) {
		return ""
	}
	csLen := int(ch[pos])<<8 | int(ch[pos+1])
	pos += 2 + csLen
	// Compression methods
	if pos >= len(ch) {
		return ""
	}
	cmLen := int(ch[pos])
	pos += 1 + cmLen
	// Extensions
	if pos+2 > len(ch) {
		return ""
	}
	extLen := int(ch[pos])<<8 | int(ch[pos+1])
	pos += 2
	extEnd := pos + extLen
	if extEnd > len(ch) {
		extEnd = len(ch)
	}
	for pos+4 <= extEnd {
		extType := int(ch[pos])<<8 | int(ch[pos+1])
		eLen := int(ch[pos+2])<<8 | int(ch[pos+3])
		pos += 4
		if pos+eLen > extEnd {
			break
		}
		if extType == 0 { // SNI extension
			sniData := ch[pos : pos+eLen]
			if len(sniData) < 2 {
				break
			}
			sniListLen := int(sniData[0])<<8 | int(sniData[1])
			_ = sniListLen
			sniPos := 2
			for sniPos+3 <= len(sniData) {
				nameType := sniData[sniPos]
				nameLen := int(sniData[sniPos+1])<<8 | int(sniData[sniPos+2])
				sniPos += 3
				if sniPos+nameLen > len(sniData) {
					break
				}
				if nameType == 0 { // host_name
					return string(sniData[sniPos : sniPos+nameLen])
				}
				sniPos += nameLen
			}
		}
		pos += eLen
	}
	return ""
}

// prefixConn wraps a net.Conn and prepends already-read bytes to the stream.
type prefixConn struct {
	net.Conn
	prefix []byte
	offset int
}

func (c *prefixConn) Read(b []byte) (int, error) {
	if c.offset < len(c.prefix) {
		n := copy(b, c.prefix[c.offset:])
		c.offset += n
		return n, nil
	}
	return c.Conn.Read(b)
}
