// Package ping asks a Minecraft server how many players it has, as the list of
// servers of the game does. It leaves nothing in the server's log.
package ping

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"time"
)

const maxResponse = 64 << 10

// timeout is for everything. The tests change it.
var timeout = 500 * time.Millisecond

// Result is what the server says. Version is text from the network: whoever shows
// it must sanitize it.
type Result struct {
	Online, Max int
	Version     string
}

// Do asks the server at addr, which is host:port. It gives up after half a second,
// or when ctx ends.
func Do(ctx context.Context, addr string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request, err := request(addr)
	if err != nil {
		return Result{}, err
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return Result{}, err
	}
	defer c.Close()
	defer context.AfterFunc(ctx, func() { c.SetDeadline(time.Unix(1, 0)) })()
	if _, err := c.Write(request); err != nil {
		return Result{}, err
	}
	data, err := readStatus(bufio.NewReader(c))
	if err != nil {
		return Result{}, err
	}
	return parse(data)
}

// request is a handshake that asks for the status, and the request for it. Every
// packet is its length, its ID and its fields.
func request(addr string) ([]byte, error) {
	host, service, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil {
		return nil, err
	}
	const anyVersion = 0xffffffff // -1
	b := []byte{0}
	b = binary.AppendUvarint(b, anyVersion)
	b = binary.AppendUvarint(b, uint64(len(host)))
	b = append(b, host...)
	b = binary.BigEndian.AppendUint16(b, uint16(port))
	b = append(b, 1) // what comes next is the status
	return append(append(binary.AppendUvarint(nil, uint64(len(b))), b...), 1, 0), nil
}

var errMalformed = errors.New("malformed answer")

// readStatus returns the JSON of the answer.
func readStatus(r *bufio.Reader) ([]byte, error) {
	size, err := binary.ReadUvarint(r)
	if err != nil {
		return nil, err
	}
	if size > maxResponse {
		return nil, fmt.Errorf("an answer of %d bytes is too big", size)
	}
	body := make([]byte, size)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	if size == 0 || body[0] != 0 {
		return nil, errMalformed
	}
	body = body[1:]
	length, n := binary.Uvarint(body)
	if n <= 0 || length != uint64(len(body)-n) {
		return nil, errMalformed
	}
	return body[n:], nil
}

func parse(data []byte) (Result, error) {
	var status struct {
		Version struct{ Name string }
		Players struct{ Online, Max *int32 }
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return Result{}, err
	}
	// A server can hide them, which does not mean that there is nobody.
	p := status.Players
	if p.Online == nil || p.Max == nil || *p.Online < 0 || *p.Max < 0 {
		return Result{}, errMalformed
	}
	return Result{Online: int(*p.Online), Max: int(*p.Max), Version: status.Version.Name}, nil
}
