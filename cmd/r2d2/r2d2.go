// r2d2: The RFSoC-to-DASTARD tube
//
// Purpose: to translate RFSoC or Abaco packets from "monitor" form to the "pktdata" form that DASTARD requires.
//
// usage: r2d2 10.0.15.100:4001
//
// Leave that running, and have Dastard connect to a resonator data source at localhost:4001, rather than at
// the actual firmware IP address (10.0.15.100 in this example).
// TODO: Let the translated source appear on localhost at a different port number than the original port.

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/usnistgov/dastard/packets"
	"golang.org/x/net/ipv4"
)

type gapStats struct {
	initialized bool
	expectedSeq uint32

	totalReceived uint64
	totalMissing  uint64
	gapEvents     uint64
	maxGap        uint32
	outOfOrder    uint64
}

func (g *gapStats) observe(seq uint32, payloadBytes int) (missing uint32, isGap bool) {
	g.totalReceived++
	if !g.initialized {
		g.initialized = true
		g.expectedSeq = seq + 1
		return 0, false
	}

	// Signed 32-bit difference handles uint32 wraparound cleanly.
	diff := int32(seq - g.expectedSeq)
	switch {
	case diff == 0:
		g.expectedSeq = seq + 1
		return 0, false

	case diff > 0:
		missing = uint32(diff)
		g.totalMissing += uint64(missing)
		g.gapEvents++
		if missing > g.maxGap {
			g.maxGap = missing
		}
		// Advance expectedSeq past the observed packet so subsequent packets align.
		g.expectedSeq = seq + 1
		return missing, true

	default:
		// diff < 0: late/reordered packet (or duplicate/wraparound anomaly)
		g.outOfOrder++
		return 0, false
	}
}

type rateMonitor struct {
	pkts    atomic.Uint64
	bytes   atomic.Uint64
	missing atomic.Uint64

	seqMu          sync.Mutex
	seqInitialized bool
	expectedSeq    uint32
	totalLost      atomic.Uint64
	gapEvents      atomic.Uint64
}

func newRateMonitor() *rateMonitor {
	return &rateMonitor{}
}

func (m *rateMonitor) recordPacket(seq uint32, pktBytes int) {
	m.pkts.Add(1)
	if pktBytes > 0 {
		m.bytes.Add(uint64(pktBytes))
	}

	m.seqMu.Lock()
	defer m.seqMu.Unlock()

	if !m.seqInitialized {
		m.seqInitialized = true
		m.expectedSeq = seq + 1
		return
	}

	diff := int32(seq - m.expectedSeq)
	if diff > 0 {
		gap := uint64(diff)
		m.missing.Add(gap)
		m.totalLost.Add(gap)
		m.gapEvents.Add(1)
		log.Printf("GAP: expected seq=%d (0x%08x), got seq=%d (0x%08x), missing=%d",
			m.expectedSeq, m.expectedSeq, seq, seq, gap)
	}
	// Advance expectedSeq past seq so subsequent in-order packets match.
	if diff >= 0 {
		m.expectedSeq = seq + 1
	}
}

func (m *rateMonitor) startPeriodicPrint(interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for range ticker.C {
			pkts := m.pkts.Swap(0)
			b := m.bytes.Swap(0)
			miss := m.missing.Swap(0)

			secs := interval.Seconds()
			pps := float64(pkts) / secs
			mbps := float64(b) / (1024 * 1024) / secs
			avgBytes := float64(0)
			if pkts > 0 {
				avgBytes = float64(b) / float64(pkts)
			}

			log.Printf("RATE: %.0f pkt/s | %.1f MB/s | avg=%.0f B/pkt | lost_win=%d | lost_total=%d (gaps=%d)",
				pps, mbps, avgBytes, miss, m.totalLost.Load(), m.gapEvents.Load())
		}
	}()
}

// Global variable (boo!): how many low-order bits to remove from the 32-bit monitor values
var bitshift int

func rewritePacket(p *packets.Packet) {

	Nframe := p.Frames()
	Nchan, _ := p.ChannelInfo()
	data, ok := p.Data.([]byte)
	if !ok {
		panic("couldn't cast p.Data to []byte")
	}

	newdata := make([]int16, 2*Nframe*Nchan)
	for i := range Nframe * Nchan {
		offset := i*16 + 8
		val1 := binary.LittleEndian.Uint32(data[offset : offset+4])
		val2 := binary.LittleEndian.Uint32(data[offset+4 : offset+8])
		atan0 := int16(int32(val1) >> bitshift)
		rot := int16(int32(val2) >> bitshift)
		newdata[i*2] = atan0
		newdata[i*2+1] = rot
	}
	dims := []int16{int16(2 * Nchan)}
	p.NewData(newdata, dims)

}

func main() {
	// Lock this goroutine to the current OS thread
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// Enforce at least one command-line argument (plus the program name itself)
	if len(os.Args) < 2 {
		log.Fatalf("Usage: %s <remote-ip:port> [nbits-to-drop]\nExample: %s 10.0.15.100:4001 4", os.Args[0], os.Args[0])
	}

	// Set up the listener
	sourceaddress := os.Args[1]
	listenAddr, err := net.ResolveUDPAddr("udp", sourceaddress)
	if err != nil {
		log.Fatal(err)
	}

	// Parse optional 2nd argument (number of low-order bits to drop); if absent, assume zero bits to drop (use lowest 16)
	if len(os.Args) == 3 {
		if dropbits, ok := strconv.Atoi(os.Args[2]); ok == nil {
			bitshift = dropbits
		} else {
			log.Fatalf("could not convert arg[2] %v to integer", os.Args[2])
		}
	}

	// Extract the port to mirror it for localhost
	_, portString, err := net.SplitHostPort(sourceaddress)
	if err != nil {
		log.Fatalf("Invalid address format. Expected host:port. Error: %v", err)
	}
	conn, err := net.ListenUDP("udp", listenAddr)
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()

	// Set buffers to 8MB (or higher, depending on your OS limits)
	conn.SetReadBuffer(8 * 1024 * 1024)
	conn.SetWriteBuffer(8 * 1024 * 1024)

	// Upgrade to an IPv4 packet connection
	packconn := ipv4.NewPacketConn(conn)

	// Set up the target destination
	target := fmt.Sprintf("localhost:%s", portString)
	targetAddr, err := net.ResolveUDPAddr("udp", target)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("R2-D2 is listening on %s, forwarding to %s", sourceaddress, target)
	mask := int32(0xffff) << bitshift
	if bitshift > 0 {
		log.Printf("R2-D2 is dropping lowest %d bits (mask 0x%8.8x)", bitshift, mask)
	} else {
		log.Printf("R2-D2 is dropping top 16 bits (mask 0x%8.8x)", mask)
	}
	translate(packconn, targetAddr)
}

func translate(packconn *ipv4.PacketConn, targetAddr *net.UDPAddr) {
	mon := newRateMonitor()
	mon.startPeriodicPrint(2 * time.Second)

	const batchSize = 32
	readMsgs := make([]ipv4.Message, batchSize)
	writeMsgs := make([]ipv4.Message, batchSize)

	// Pre-allocate multiple read and write buffers
	for i := range readMsgs {
		// Crucial: Each message MUST have its own independent backing array
		readMsgs[i].Buffers = [][]byte{make([]byte, 8192)}
		writeMsgs[i].Buffers = [][]byte{make([]byte, 8192)}
	}

	var payloadReader bytes.Reader
	for {
		// Read batch of incoming packets
		n, err := packconn.ReadBatch(readMsgs, 0)
		if err != nil {
			log.Println("Read error:", err)
			continue
		}

		for i := range n {
			// Extract the payload using the N field (bytes read)
			payloadLen := readMsgs[i].N
			incomingData := readMsgs[i].Buffers[0][:payloadLen]
			payloadReader.Reset(incomingData)

			packet, err := packets.ReadPacket(&payloadReader)
			if err != nil {
				log.Println("Packet generation error:", err)
				continue
			}
			mon.recordPacket(packet.SequenceNumber(), payloadLen)

			var (
				stats          gapStats
				lastReport     = time.Now()
				bytesThisWin   atomic.Uint64
				pktsThisWin    atomic.Uint64
				missingThisWin atomic.Uint64
			)

			seq := packet.SequenceNumber()
			if missing, isGap := stats.observe(seq, payloadLen); isGap {
				missingThisWin.Add(uint64(missing))
				expectedJustSaw := seq - missing
				if missing >= 10 || stats.gapEvents <= 20 {
					log.Printf("GAP: saw seq=%d (0x%08x), expected=%d (0x%08x), missing=%d packets",
						seq, seq, expectedJustSaw, expectedJustSaw, missing)
				}
			}
			bytesThisWin.Add(uint64(payloadLen))
			pktsThisWin.Add(1)

			// Periodic health summary every 2 seconds
			if now := time.Since(lastReport); now >= 2*time.Second {
				secs := now.Seconds()
				b := bytesThisWin.Swap(0)
				pkts := pktsThisWin.Swap(0)
				miss := missingThisWin.Swap(0)
				mbps := float64(b) / (1024 * 1024) / secs
				pps := float64(pkts) / secs
				log.Printf("STATS: %.1f MB/s | %.0f pkt/s | window_lost=%d | total_lost=%d across %d gaps (max_gap=%d, ooo=%d)",
					mbps, pps, miss, stats.totalMissing, stats.gapEvents, stats.maxGap, stats.outOfOrder)
				lastReport = time.Now()
			}

			rewritePacket(packet)
			newLen := packet.Length()

			// Prepare the write message
			writeMsgs[i].N = newLen
			writeMsgs[i].Addr = targetAddr
			writeMsgs[i].Buffers[0] = packet.Bytes()
		}

		// Write all processed packets in a single system call
		// We slice writeMsgs[:n] to only send the packets we just translated
		_, err = packconn.WriteBatch(writeMsgs[:n], 0)
		if err != nil {
			log.Println("Write error:", err)
		}
	}
}
