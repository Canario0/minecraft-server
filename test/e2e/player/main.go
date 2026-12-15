// Command player joins a Minecraft server that does not check accounts, as a game would,
// and stays there doing nothing. It prints "joined" once it is in, "heard: TEXT" for each
// packet with TEXT in it, and "left: WHY" at the end. The end to end test uses it.
//
//	player ADDRESS NAME SECONDS TEXT
//
// It knows only what is needed to get in: no compression, no encryption and no mods.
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

// The packets that it handles, by state.
const (
	loginDisconnect   = 0x00
	loginSuccess      = 0x02
	loginCompression  = 0x03
	loginAcknowledged = 0x03 // sent

	configDisconnect = 0x02
	configFinish     = 0x03
	configKeepAlive  = 0x04
	configKnownPacks = 0x0f
	sentFinished     = 0x03
	sentKeepAlive    = 0x04
	sentKnownPacks   = 0x07
)

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintln(os.Stderr, "usage: player ADDRESS NAME SECONDS TEXT")
		os.Exit(2)
	}
	seconds, err := strconv.Atoi(os.Args[3])
	if err != nil {
		fail(err)
	}
	if err := play(os.Args[1], os.Args[2], time.Duration(seconds)*time.Second, os.Args[4]); err != nil {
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

func play(addr, name string, stay time.Duration, text string) error {
	number, err := protocol(addr)
	if err != nil {
		return err
	}
	c, err := dial(addr)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	if err := c.send(0, handshake(addr, number, 2)); err != nil {
		return err
	}
	if err := c.send(0, str(name), make([]byte, 16)); err != nil {
		return err
	}
	state := "login"
	for {
		id, body, err := c.receive()
		if err != nil {
			switch {
			case state == "play" && errors.Is(err, os.ErrDeadlineExceeded):
				fmt.Println("left: it was time")
				return nil
			case state == "play" && errors.Is(err, io.EOF):
				fmt.Println("left: the server closed")
				return nil
			}
			return fmt.Errorf("in %s: %w", state, err)
		}
		switch {
		case state == "login" && id == loginSuccess:
			if err := c.send(loginAcknowledged); err != nil {
				return err
			}
			state = "configuration"
		case state == "login" && id == loginDisconnect:
			return fmt.Errorf("refused: %s", words(body))
		case state == "login" && id == loginCompression:
			return errors.New("the server compresses: set network-compression-threshold=-1")
		case state == "login":
			return fmt.Errorf("packet %#x while logging in", id)
		case state == "configuration" && id == configKnownPacks:
			err = c.send(sentKnownPacks, []byte{0})
		case state == "configuration" && id == configKeepAlive:
			err = c.send(sentKeepAlive, body)
		case state == "configuration" && id == configDisconnect:
			return fmt.Errorf("refused: %s", words(body))
		case state == "configuration" && id == configFinish:
			err = c.send(sentFinished)
			state = "play"
			c.SetDeadline(time.Now().Add(stay))
			fmt.Println("joined")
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
