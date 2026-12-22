// SPDX-License-Identifier: GPL-3.0-only

// Command player joins a Minecraft server that does not check accounts, as a game would,
// and stays there doing nothing but answering the keep-alives. It prints "joined" once it is
// in, "heard: TEXT" for each packet with TEXT in it, and "left: WHY" at the end, with what
// the server said if it said why.
//
//	player PACKETS ADDRESS NAME SECONDS TEXT
//
// PACKETS is the packets.json that the server jar writes with --reports: the numbers of the
// packets change between versions of the game. It knows only what is needed to get in: no
// compression, no encryption and no mods.
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// packets are the numbers of the packets, by state, direction and name.
type packets map[string]map[string]map[string]struct {
	ID int `json:"protocol_id"`
}

// id returns the number of a packet, like "play", "clientbound", "keep_alive".
func (p packets) id(state, direction, name string) byte {
	packet, ok := p[state][direction]["minecraft:"+name]
	if !ok {
		fail(fmt.Errorf("the report has no %s %s %s", state, direction, name))
	}
	return byte(packet.ID)
}

func main() {
	if len(os.Args) != 6 {
		fmt.Fprintln(os.Stderr, "usage: player PACKETS ADDRESS NAME SECONDS TEXT")
		os.Exit(2)
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail(err)
	}
	var p packets
	if err := json.Unmarshal(data, &p); err != nil {
		fail(err)
	}
	seconds, err := strconv.Atoi(os.Args[4])
	if err != nil {
		fail(err)
	}
	if err := play(p, os.Args[2], os.Args[3], time.Duration(seconds)*time.Second, os.Args[5]); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Println("left:", err)
	os.Exit(1)
}

type conn struct {
	net.Conn
	r *bufio.Reader
}

func dial(addr string) (*conn, error) {
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return &conn{c, bufio.NewReader(c)}, nil
}

func (c *conn) send(id byte, fields ...[]byte) error {
	body := []byte{id}
	for _, f := range fields {
		body = append(body, f...)
	}
	_, err := c.Write(append(binary.AppendUvarint(nil, uint64(len(body))), body...))
	return err
}

func (c *conn) receive() (id byte, body []byte, err error) {
	n, err := binary.ReadUvarint(c.r)
	if err != nil {
		return 0, nil, err
	}
	if n == 0 || n > 8<<20 {
		return 0, nil, fmt.Errorf("a packet of %d bytes", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(c.r, p); err != nil {
		return 0, nil, err
	}
	return p[0], p[1:], nil
}

func str(s string) []byte { return append(binary.AppendUvarint(nil, uint64(len(s))), s...) }

func handshake(addr string, protocol int, next byte) []byte {
	host, port, _ := net.SplitHostPort(addr)
	n, _ := strconv.Atoi(port)
	b := binary.AppendUvarint(nil, uint64(uint32(protocol)))
	b = append(b, str(host)...)
	b = binary.BigEndian.AppendUint16(b, uint16(n))
	return append(b, next)
}

// protocol asks the server for the number of its protocol, as the list of servers does.
func protocol(addr string) (int, error) {
	c, err := dial(addr)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if err := c.send(0, handshake(addr, -1, 1)); err != nil {
		return 0, err
	}
	if err := c.send(0); err != nil {
		return 0, err
	}
	_, body, err := c.receive()
	if err != nil {
		return 0, err
	}
	_, n := binary.Uvarint(body)
	if n <= 0 {
		return 0, errors.New("a status that cannot be read")
	}
	var status struct{ Version struct{ Protocol int } }
	if err := json.Unmarshal(body[n:], &status); err != nil {
		return 0, err
	}
	return status.Version.Protocol, nil
}

func play(p packets, addr, name string, stay time.Duration, text string) error {
	// Just after it is ready, Minecraft may close the first connections.
	number, err := protocol(addr)
	for end := time.Now().Add(10 * time.Second); err != nil && time.Now().Before(end); {
		time.Sleep(500 * time.Millisecond)
		number, err = protocol(addr)
	}
	if err != nil {
		return err
	}
	c, err := dial(addr)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	if err := c.send(p.id("handshake", "serverbound", "intention"), handshake(addr, number, 2)); err != nil {
		return err
	}
	if err := c.send(p.id("login", "serverbound", "hello"), str(name), make([]byte, 16)); err != nil {
		return err
	}
	in := func(state, name string) byte { return p.id(state, "clientbound", name) }
	out := func(state, name string) byte { return p.id(state, "serverbound", name) }
	state := "login"
	for {
		id, body, err := c.receive()
		if err != nil {
			switch {
			case state == "play" && errors.Is(err, os.ErrDeadlineExceeded):
				fmt.Println("left: it was time")
				return nil
			case state == "play" && errors.Is(err, io.EOF):
				fmt.Println("left: closed without a word")
				return nil
			}
			return fmt.Errorf("in %s: %w", state, err)
		}
		switch {
		case state == "login" && id == in(state, "login_finished"):
			err = c.send(out(state, "login_acknowledged"))
			state = "configuration"
		case state == "login" && id == in(state, "login_disconnect"):
			return fmt.Errorf("refused: %s", words(body))
		case state == "login" && id == in(state, "login_compression"):
			return errors.New("the server compresses: set network-compression-threshold=-1")
		case state == "login":
			return fmt.Errorf("packet %#x while logging in", id)
		case state == "configuration" && id == in(state, "select_known_packs"):
			err = c.send(out(state, "select_known_packs"), []byte{0})
		case state == "configuration" && id == in(state, "keep_alive"):
			err = c.send(out(state, "keep_alive"), body)
		case state == "configuration" && id == in(state, "disconnect"):
			return fmt.Errorf("refused: %s", words(body))
		case state == "configuration" && id == in(state, "finish_configuration"):
			err = c.send(out(state, "finish_configuration"))
			state = "play"
			c.SetDeadline(time.Now().Add(stay))
			fmt.Println("joined")
		case state == "play" && id == in(state, "keep_alive"):
			err = c.send(out(state, "keep_alive"), body)
		case state == "play" && id == in(state, "disconnect"):
			fmt.Println("left: told", words(body))
			return nil
		case state == "play" && strings.Contains(string(body), text):
			fmt.Println("heard:", words(body))
		}
		if err != nil {
			return err
		}
	}
}

// words keeps the runs of printable text of a packet.
func words(b []byte) string {
	var out []string
	for _, w := range strings.FieldsFunc(string(b), func(r rune) bool { return !unicode.IsPrint(r) || r == unicode.ReplacementChar }) {
		if len(w) > 2 {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}
