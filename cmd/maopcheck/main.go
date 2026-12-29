// Command maopcheck transcodes one file to MAOP/Opus and validates the
// stream structure (header + uint32le-length-prefixed 20ms packets).
package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"musicassistant/internal/transcode"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: maopcheck <in> <out.maop>")
		os.Exit(2)
	}
	err := transcode.TranscodeToOpus(os.Args[1], os.Args[2], 96000, 0)
	if err != nil {
		fmt.Println("transcode error:", err)
		os.Exit(1)
	}
	f, err := os.Open(os.Args[2])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	defer f.Close()
	var hdr [8]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		fmt.Println("read header failed:", err)
		os.Exit(1)
	}
	if string(hdr[:4]) != "MAOP" || hdr[4] != 1 {
		fmt.Println("bad header:", hdr)
		os.Exit(1)
	}
	ch, ms := hdr[5], hdr[6]
	st, err := f.Stat()
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	size := st.Size()
	pos := int64(8)
	packets, bytes := 0, 0
	for {
		var lbuf [4]byte
		_, err := io.ReadFull(f, lbuf[:])
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Println("bad packet framing:", err)
			os.Exit(1)
		}
		l := binary.LittleEndian.Uint32(lbuf[:])
		if l == 0 || l > 4<<20 {
			fmt.Println("bad packet length:", l)
			os.Exit(1)
		}
		if pos+int64(4)+int64(l) > size {
			fmt.Printf("truncated packet %d at offset %d (need %d, have %d)\n", packets, pos, l, size-pos-4)
			os.Exit(1)
		}
		if _, err := f.Seek(int64(l), io.SeekCurrent); err != nil {
			fmt.Println("seek failed:", err)
			os.Exit(1)
		}
		packets++
		bytes += int(l) + 4
		pos += int64(4) + int64(l)
	}
	if pos != size {
		fmt.Printf("trailing garbage: pos=%d size=%d\n", pos, size)
		os.Exit(1)
	}
	fmt.Printf("OK magic=MAOP ver=1 channels=%d packetMs=%d packets=%d audio=%.1fs bytes=%d\n",
		ch, ms, packets, float64(packets*int(ms))/1000, bytes)
}