// Package mctest provides tiny local fake Minecraft servers for tests (no public servers needed).
package mctest

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"sync"
	"sync/atomic"
)

// JavaServer answers Server List Ping (status + ping) over TCP.
type JavaServer struct {
	ln       net.Listener
	mu       sync.Mutex
	version  string
	online   int
	max      int
	sample   []string
	Requests atomic.Int64
}

func NewJavaServer(version string, online, max int, sample ...string) (*JavaServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &JavaServer{ln: ln, version: version, online: online, max: max, sample: sample}
	go s.serve()
	return s, nil
}

func (s *JavaServer) Port() uint16 { return uint16(s.ln.Addr().(*net.TCPAddr).Port) }
func (s *JavaServer) Close()       { _ = s.ln.Close() }

func (s *JavaServer) serve() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(c)
	}
}

func readVarInt(r io.ByteReader) (int32, error) {
	var v uint32
	for i := 0; i < 5; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint32(b&0x7F) << (7 * i)
		if b&0x80 == 0 {
			return int32(v), nil
		}
	}
	return 0, fmt.Errorf("varint too long")
}

func writeVarInt(w *bytes.Buffer, v int32) {
	u := uint32(v)
	for {
		if u&^0x7F == 0 {
			w.WriteByte(byte(u))
			return
		}
		w.WriteByte(byte(u&0x7F | 0x80))
		u >>= 7
	}
}

func readPacket(r *bufio.Reader) ([]byte, error) {
	n, err := readVarInt(r)
	if err != nil {
		return nil, err
	}
	if n < 0 || n > 1<<16 {
		return nil, fmt.Errorf("bad length")
	}
	buf := make([]byte, n)
	_, err = io.ReadFull(r, buf)
	return buf, err
}

func writePacket(w io.Writer, payload []byte) error {
	var b bytes.Buffer
	writeVarInt(&b, int32(len(payload)))
	b.Write(payload)
	_, err := w.Write(b.Bytes())
	return err
}

func (s *JavaServer) handle(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	if _, err := readPacket(r); err != nil { // handshake
		return
	}
	for {
		p, err := readPacket(r)
		if err != nil || len(p) == 0 {
			return
		}
		switch p[0] {
		case 0x00: // status request
			s.Requests.Add(1)
			s.mu.Lock()
			sample := []map[string]string{}
			for i, n := range s.sample {
				sample = append(sample, map[string]string{"name": n, "id": fmt.Sprintf("00000000-0000-0000-0000-%012d", i)})
			}
			body, _ := json.Marshal(map[string]any{
				"version":     map[string]any{"name": s.version, "protocol": 767},
				"players":     map[string]any{"online": s.online, "max": s.max, "sample": sample},
				"description": map[string]any{"text": "§aFake §lserver"},
				"favicon":     Favicon,
			})
			s.mu.Unlock()
			var b bytes.Buffer
			b.WriteByte(0x00)
			writeVarInt(&b, int32(len(body)))
			b.Write(body)
			if writePacket(c, b.Bytes()) != nil {
				return
			}
		case 0x01: // ping -> pong with same payload
			if writePacket(c, p) != nil {
				return
			}
			return
		}
	}
}

// BedrockServer answers RakNet unconnected pings over UDP.
type BedrockServer struct {
	conn     *net.UDPConn
	mu       sync.Mutex
	version  string
	online   int
	max      int
	Requests atomic.Int64
}

var raknetMagic = []byte{0x00, 0xff, 0xff, 0x00, 0xfe, 0xfe, 0xfe, 0xfe, 0xfd, 0xfd, 0xfd, 0xfd, 0x12, 0x34, 0x56, 0x78}

func NewBedrockServer(version string, online, max int) (*BedrockServer, error) {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, err
	}
	s := &BedrockServer{conn: conn, version: version, online: online, max: max}
	go s.serve()
	return s, nil
}

func (s *BedrockServer) Port() uint16 { return uint16(s.conn.LocalAddr().(*net.UDPAddr).Port) }
func (s *BedrockServer) Close()       { _ = s.conn.Close() }

func (s *BedrockServer) serve() {
	buf := make([]byte, 2048)
	for {
		n, addr, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n < 9 || (buf[0] != 0x01 && buf[0] != 0x02) {
			continue
		}
		s.Requests.Add(1)
		pingTime := buf[1:9]
		s.mu.Lock()
		motd := fmt.Sprintf("MCPE;Fake Bedrock;712;%s;%d;%d;1234567890;World;Survival;1;19132;19133;", s.version, s.online, s.max)
		s.mu.Unlock()
		var b bytes.Buffer
		b.WriteByte(0x1c)
		b.Write(pingTime)
		_ = binary.Write(&b, binary.BigEndian, int64(1234567890))
		b.Write(raknetMagic)
		_ = binary.Write(&b, binary.BigEndian, uint16(len(motd)))
		b.WriteString(motd)
		_, _ = s.conn.WriteToUDP(b.Bytes(), addr)
	}
}

// ClosedTCPPort returns a localhost port with nothing listening (connection refused).
func ClosedTCPPort() uint16 {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	p := uint16(ln.Addr().(*net.TCPAddr).Port)
	_ = ln.Close()
	return p
}

// SilentUDPPort returns a UDP port bound by a socket that never answers (timeout), plus its closer.
func SilentUDPPort() (uint16, func()) {
	c, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	return uint16(c.LocalAddr().(*net.UDPAddr).Port), func() { _ = c.Close() }
}

// Favicon is the server icon the fake Java server sends: a valid 1x1 PNG data URL.
var Favicon = func() string {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1, 1)))
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes())
}()
