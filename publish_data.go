package dastard

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/ipc"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/usnistgov/dastard/internal/getbytes"
	"github.com/usnistgov/dastard/internal/ljh"
	"github.com/usnistgov/dastard/internal/off"
	"gonum.org/v1/gonum/mat"

	"github.com/pebbe/zmq4"
)

// DataPublisher contains many optional methods for publishing data; any Writers that are non-nil
// will be used in each call to PublishData. One instance of this object exists for each data channel.
type DataPublisher struct {
	PubRecordsChan   chan []*DataRecord
	PubSummariesChan chan []*DataRecord
	LJH22            *ljh.Writer
	LJH3             *ljh.Writer3
	OFF              *off.Writer
	UniPub           *UnifiedPublisher
	WritingPaused    bool
	numberWritten    int // integrates up the total number written; reset any time writing starts or stops
}

// SetPause changes the paused state to the value of `pause`
func (dp *DataPublisher) SetPause(pause bool) {
	dp.WritingPaused = pause
	dp.Flush()
}

// Flush calls Flush for each active writer that has a Flush command (LJH22, LJH3, OFF)
func (dp *DataPublisher) Flush() {
	if dp.HasLJH22() {
		dp.LJH22.Flush()
	}
	if dp.HasLJH3() {
		dp.LJH3.Flush()
	}
	if dp.HasOFF() {
		dp.OFF.Flush()
	}
}

// SetOFF adds an OFF writer to dp, the .file attribute is nil, and will be instantiated upon next call to dp.WriteRecord
func (dp *DataPublisher) SetOFF(ChannelIndex int, Presamples int, Samples int, FramesPerSample int,
	Timebase float64, TimestampOffset time.Time,
	NumberOfRows, NumberOfColumns, NumberOfChans, SubframeDivisions, rowNum, colNum, SubframeOffset int,
	FileName, sourceName, chanName string, ChannelNumberMatchingName int,
	Projectors *mat.Dense, Basis *mat.Dense, ModelDescription string, pixel Pixel) {
	ReadoutInfo := off.TimeDivisionMultiplexingInfo{
		NumberOfRows:      NumberOfRows,
		NumberOfColumns:   NumberOfColumns,
		NumberOfChans:     NumberOfChans,
		SubframeDivisions: SubframeDivisions,
		ColumnNum:         colNum,
		RowNum:            rowNum,
		SubframeOffset:    SubframeOffset}
	PixelInfo := off.PixelInfo{XPosition: pixel.X, YPosition: pixel.Y, Name: pixel.Name}
	w := off.NewWriter(FileName, ChannelIndex, chanName, ChannelNumberMatchingName, Presamples, Samples, Timebase,
		Projectors, Basis, ModelDescription, Build.Version, Build.Githash, sourceName, ReadoutInfo, PixelInfo)
	dp.OFF = w
	dp.numberWritten = 0
}

// HasOFF returns true if OFF is non-nil; used to decide if writing to OFF should occur
func (dp *DataPublisher) HasOFF() bool {
	return dp.OFF != nil
}

// RemoveOFF closes any existing OFF file and assign .OFF=nil
func (dp *DataPublisher) RemoveOFF() {
	if dp.OFF != nil {
		dp.OFF.Close()
	}
	dp.OFF = nil
	dp.numberWritten = 0

}

// SetLJH3 adds an LJH3 writer to dp, the .file attribute is nil, and will be instantiated upon next call to dp.WriteRecord
func (dp *DataPublisher) SetLJH3(ChannelIndex int, Timebase float64,
	NumberOfRows, NumberOfColumns, SubframeDivisions, SubframeOffset int,
	FileName string) {
	w := ljh.Writer3{
		ChannelIndex:      ChannelIndex,
		Timebase:          Timebase,
		NumberOfRows:      NumberOfRows,
		NumberOfColumns:   NumberOfColumns,
		SubframeDivisions: SubframeDivisions,
		SubframeOffset:    SubframeOffset,
		FileName:          FileName,
	}
	dp.LJH3 = &w
	dp.WritingPaused = false
	dp.numberWritten = 0
}

// HasLJH3 returns true if LJH3 is non-nil, eg if writing to LJH3 is occuring
func (dp *DataPublisher) HasLJH3() bool {
	return dp.LJH3 != nil
}

// RemoveLJH3 closes existing LJH3 file and assign .LJH3=nil
func (dp *DataPublisher) RemoveLJH3() {
	if dp.LJH3 != nil {
		dp.LJH3.Close()
	}
	dp.LJH3 = nil
	dp.numberWritten = 0
}

// SetLJH22 adds an LJH22 writer to dp.
// The Writer.file attribute is nil and will be instantiated upon next call to dp.WriteRecord
func (dp *DataPublisher) SetLJH22(ChannelIndex int, Presamples int, Samples int,
	FramesPerSample int, Timebase float64, TimestampOffset time.Time,
	NumberOfRows, NumberOfColumns, NumberOfChans, SubframeDivisions, rowNum, colNum, SubframeOffset int,
	FileName, sourceName, chanName string, ChannelNumberMatchingName int, pixel Pixel) {
	w := ljh.Writer{
		ChannelIndex:              ChannelIndex,
		Presamples:                Presamples,
		Samples:                   Samples,
		FramesPerSample:           FramesPerSample,
		Timebase:                  Timebase,
		TimestampOffset:           TimestampOffset,
		NumberOfRows:              NumberOfRows,
		NumberOfColumns:           NumberOfColumns,
		NumberOfChans:             NumberOfChans,
		SubframeDivisions:         SubframeDivisions,
		FileName:                  FileName,
		DastardVersion:            Build.Version,
		GitHash:                   Build.Githash,
		ChanName:                  chanName,
		ChannelNumberMatchingName: ChannelNumberMatchingName,
		SourceName:                sourceName,
		ColumnNum:                 colNum,
		RowNum:                    rowNum,
		SubframeOffset:            SubframeOffset,
		PixelXPosition:            pixel.X,
		PixelYPosition:            pixel.Y,
		PixelName:                 pixel.Name,
	}
	dp.LJH22 = &w
	dp.WritingPaused = false
	dp.numberWritten = 0
}

// HasLJH22 returns true if LJH22 is non-nil; used to decide if writing to LJH22 should occur
func (dp *DataPublisher) HasLJH22() bool {
	return dp.LJH22 != nil
}

// RemoveLJH22 closes existing LJH22 file and assigns .LJH22=nil
func (dp *DataPublisher) RemoveLJH22() {
	if dp.LJH22 != nil {
		dp.LJH22.Close()
	}
	dp.LJH22 = nil
	dp.numberWritten = 0
}

// HasPubRecords return true if publishing records on PortTrigs Pub is occuring
func (dp *DataPublisher) HasPubRecords() bool {
	return dp.PubRecordsChan != nil
}

// SetPubRecords starts publishing records with zmq4 over tcp at port=PortTrigs
func (dp *DataPublisher) SetPubRecords() {
	if PubRecordsChan == nil {
		configurePubRecordsSocket()
	}
	if dp.PubRecordsChan == nil {
		dp.PubRecordsChan = PubRecordsChan
	}
}

// RemovePubRecords stops publishing records on PortTrigs
func (dp *DataPublisher) RemovePubRecords() {
	dp.PubRecordsChan = nil
}

// HasPubSummaries return true if publishing summaries on PortSummaries Pub is occuring
func (dp *DataPublisher) HasPubSummaries() bool {
	return dp.PubSummariesChan != nil
}

// SetPubSummaries starts publishing records with zmq4 over tcp at port=PortSummaries
func (dp *DataPublisher) SetPubSummaries() {
	if PubSummariesChan == nil {
		configurePubSummariesSocket()
	}
	if dp.PubSummariesChan == nil {
		dp.PubSummariesChan = PubSummariesChan
	}
}

// RemovePubSummaries stop publing summaries on PortSummaires
func (dp *DataPublisher) RemovePubSummaries() {
	dp.PubSummariesChan = nil
}

// PublishData publishes each record in the slice `records` onto each
// active specific publisher, including the ZMQ record port, the ZMQ
// summary port, and the 3 possible disk file types (LJH22, LJH3, OFF).
// The first step is to publish the full record and/or a record summary to the relevant ZMQ ports.
// The second is to store the records into any active LJH22, LJH3, and/or OFF writers.
func (dp *DataPublisher) PublishData(records []*DataRecord) error {
	if len(records) == 0 {
		return nil
	}

	// Track whether the records have been written to disk by any publisher
	wrote := false

	// Publish the records to the ZMQ ports for full records and/or record summaries.
	if dp.HasPubRecords() {
		dp.PubRecordsChan <- records
	}
	if dp.HasPubSummaries() {
		dp.PubSummariesChan <- records
	}

	// Send data to the all-channel unified publisher, if any, for Arrows file writing AND ZMQ publishing.
	if dp.UniPub != nil {
		wrote = true
		dp.UniPub.RecordsChan <- records
	}

	// If writing is paused or there are no active file outputs, then we are done publishing.
	if dp.WritingPaused {
		return nil
	}

	// LJH and OFF files are _not_ created until they are needed, so each type first checks if the file
	// is already opened and has a header written.
	if dp.HasLJH22() {
		if !dp.LJH22.HeaderWritten {
			err := dp.LJH22.CreateFile()
			if err != nil {
				return err
			}
			t0 := records[0].trigTime
			dp.LJH22.WriteHeader(t0)
		}
		for _, record := range records {
			nano := record.trigTime.UnixNano()
			dp.LJH22.WriteRecord(int64(record.trigFrame), int64(nano)/1000, rawTypeToUint16(record.data))
		}
		wrote = true
	}
	if dp.HasLJH3() {
		if !dp.LJH3.HeaderWritten {
			err := dp.LJH3.CreateFile()
			if err != nil {
				return err
			}
			dp.LJH3.WriteHeader()
		}
		for _, record := range records {
			nano := record.trigTime.UnixNano()
			dp.LJH3.WriteRecord(int32(record.presamples+1), int64(record.trigFrame), int64(nano)/1000, rawTypeToUint16(record.data))
		}
		wrote = true
	}
	if dp.HasOFF() {
		if !dp.OFF.HeaderWritten() {
			err := dp.OFF.CreateFile()
			if err != nil {
				return err
			}
			dp.OFF.WriteHeader()
		}
		for _, record := range records {
			modelCoefs := make([]float32, len(record.modelCoefs))
			for i, v := range record.modelCoefs {
				modelCoefs[i] = float32(v)
			}
			err := dp.OFF.WriteRecord(int32(len(record.data)), int32(record.presamples), int64(record.trigFrame), record.trigTime.UnixNano(),
				float32(record.pretrigMean), float32(record.pretrigDelta), float32(record.residualStdDev), modelCoefs)
			if err != nil {
				return err
			}
		}
		wrote = true
	}

	// By using the wrote boolean, we avoid double-counting number of records written.
	if wrote {
		dp.numberWritten += len(records)
	}
	return nil
}

// messageSummaries makes a message with the following format for publishing on portTrigs
// Structure of the message header is defined in BINARY_FORMATS.md
// uint16: channel number
// uint16: header version number
// uint32: bits: Presamples
// uint32: length of record
// float32: pretrigMean
// float32: peakValue
// float32: pulseRMS
// float32: pulseAverage
// float32: residualStdDev
// uint64: UnixNano trigTime
// uint64: trigFrame
//
//	end of first message packet
//	modelCoefs, each coef is float32, length can vary
func messageSummaries(rec *DataRecord) [][]byte {
	const headerVersion = uint16(0)

	header := new(bytes.Buffer)
	header.Write(getbytes.FromUint16(uint16(rec.channelNumber)))
	header.Write(getbytes.FromUint16(headerVersion))
	header.Write(getbytes.FromUint32(uint32(rec.presamples)))
	header.Write(getbytes.FromUint32(uint32(len(rec.data))))
	header.Write(getbytes.FromFloat32(float32(rec.pretrigMean)))
	header.Write(getbytes.FromFloat32(float32(rec.peakValue)))
	header.Write(getbytes.FromFloat32(float32(rec.pulseRMS)))
	header.Write(getbytes.FromFloat32(float32(rec.pulseAverage)))
	header.Write(getbytes.FromFloat32(float32(rec.residualStdDev)))
	nano := rec.trigTime.UnixNano()
	header.Write(getbytes.FromInt64(nano))
	header.Write(getbytes.FromInt64(int64(rec.trigFrame)))

	return [][]byte{header.Bytes(), getbytes.FromSliceFloat64(rec.modelCoefs)}
}

// messageRecords makes a message with the following format for publishing on portTrigs
// Structure of the message header is defined in BINARY_FORMATS.md
// uint16: channel number
// uint8: header version number
// uint8: code for data type (0-1 = 8 bits; 2-3 = 16; 4-5 = 32; 6-7 = 64; odd=uint; even=int)
// uint32: # of pre-trigger samples
// uint32: # of samples, total
// float32: sample period, in seconds (float)
// float32: volts per arb conversion (float)
// uint64: trigger time, in ns since epoch 1970
// uint64: trigger frame #
// end of first message packet
// data, each sample is uint16, length given above
func messageRecords(rec *DataRecord) [][]byte {

	const headerVersion = uint8(0)
	dataType := uint8(3)
	// DataSegment.signed is set deep within a source,
	// then dsp.signed is set equal to DataSegment.signed in process data,
	// then DataRecord.signed is set equal to dsp.signed when record is generated.
	if rec.signed {
		dataType = uint8(2)
	}
	header := new(bytes.Buffer)
	header.Write(getbytes.FromUint16(uint16(rec.channelNumber)))
	header.Write(getbytes.FromUint8(headerVersion))
	header.Write(getbytes.FromUint8(dataType))
	header.Write(getbytes.FromUint32(uint32(rec.presamples)))
	header.Write(getbytes.FromUint32(uint32(len(rec.data))))
	header.Write(getbytes.FromFloat32(rec.sampPeriod))
	header.Write(getbytes.FromFloat32(rec.voltsPerArb))
	nano := rec.trigTime.UnixNano()
	header.Write(getbytes.FromInt64(nano))
	header.Write(getbytes.FromUint64(uint64(rec.trigFrame)))

	data := rawTypeToBytes(rec.data)
	return [][]byte{header.Bytes(), data}
}

// Two library-global variables to allow sharing of zmq publisher sockets:

// PubRecordsChan is used to enable multiple different DataPublishers to publish on the same zmq pub socket
var PubRecordsChan chan []*DataRecord

// PubSummariesChan is used to enable multiple different DataPublishers to publish on the same zmq pub socket
var PubSummariesChan chan []*DataRecord

// configurePubRecordsSocket should be run exactly one time.
// It initializes PubRecordsChan and launches a goroutine
// that reads from PubRecordsChan and publishes records on a ZMQ PUB socket at port PortTrigs.
// This way even if goroutines in different threads want to publish records, they all use the same
// zmq port. The goroutine can be stopped by closing PubRecordsChan.
func configurePubRecordsSocket() error {
	if PubRecordsChan != nil {
		return fmt.Errorf("run configurePubRecordsSocket only one time")
	}
	var err error
	PubRecordsChan, err = startSocket(Ports.Trigs, messageRecords)
	return err
}

// configurePubSummariesSocket should be run exactly one time; analogue of configurePubRecordsSocket
func configurePubSummariesSocket() error {
	if PubSummariesChan != nil {
		return fmt.Errorf("run configurePubSummariesSocket only one time")
	}
	var err error
	PubSummariesChan, err = startSocket(Ports.Summaries, messageSummaries)
	return err
}

// startSocket sets up a ZMQ publisher socket and starts a goroutine to publish
// messages based on any records that appear on a new channel. Returns the
// channel for other routines to fill. Close that channel to destroy the socket.
func startSocket(port int, converter func(*DataRecord) [][]byte) (chan []*DataRecord, error) {

	// Not totally sure how to choose this, but it should probably be
	// at least as large as number of channels.
	const publishChannelDepth = 500
	pubchan := make(chan []*DataRecord, publishChannelDepth)

	//  Socket to talk to clients
	hostname := fmt.Sprintf("tcp://*:%d", port)
	pubSocket, err := zmq4.NewSocket(zmq4.PUB)
	if err != nil {
		return nil, err
	}
	pubSocket.SetSndhwm(100)
	if err = pubSocket.Bind(hostname); err != nil {
		return nil, err
	}

	go func() {
		for {
			records, ok := <-pubchan
			if !ok { // Destroy socket when pubchan is closed and drained
				pubSocket.Close()
				return
			}
			for _, record := range records {
				message := converter(record)
				if _, err := pubSocket.SendMessage(message); err != nil {
					ProblemLogger.Println("zmq send error publishing a triggered record:", err)
				}
			}
		}
	}()
	return pubchan, nil
}

// Define how often pulses are published to ZMQ and to disk
const ARROWZMQTICK = time.Millisecond * 250
const ARROWFILETICK = time.Second * 1

// Define when an Arrow IPC file on disk is rotated (it has a max duration and a max size)
// The max size is a soft limit--we rotate only *after* hitting that size, because that's easy.
const ARROWFILETIME = time.Minute * 10
const ARROWMAXFILESIZE = 500_000_000

// countingFileWriter wraps an os.File to track the number of bytes actually written.
type countingFileWriter struct {
	file         *os.File
	bytesWritten int64
}

func (cw *countingFileWriter) Write(p []byte) (int, error) {
	n, err := cw.file.Write(p)
	cw.bytesWritten += int64(n)
	return n, err
}

func (cw *countingFileWriter) Close() error {
	if cw.file == nil {
		return nil
	}
	err := cw.file.Close()
	cw.file = nil
	return err
}

type ArrowWriter struct {
	NChan           int
	ChanGroups      []GroupIndex
	Frametime       float64
	SubframeDiv     int
	SourceName      string
	FilenamePattern string
	LastFilename    string
	NextFileNumber  int
	NSamples        int
	NPresamples     int
	runID           *int
	firstFrameTime  time.Time
	isWriting       bool
	isPaused        bool
	experimentState *string
	schema          *arrow.Schema
	openFile        *countingFileWriter
	builder         *array.RecordBuilder
	writer          *ipc.Writer
	socket          *zmq4.Socket
	control         chan any
}

func (aw *ArrowWriter) initArrowBuilder() error {
	if aw.NSamples <= 0 {
		return fmt.Errorf("nsamples must be positive, got %d", aw.NSamples)
	}

	// Define the data schema. This `pulseType`` means an array[uint16] of fixed size aw.NSamples
	// Even though some channels are actually [int16], we will unify the treatment here, and leave it
	// to consumers to re-cast as [int16] when necessary.
	pulseType := arrow.FixedSizeListOf(int32(aw.NSamples), arrow.PrimitiveTypes.Uint16)
	aw.schema = arrow.NewSchema([]arrow.Field{
		{Name: "pulse", Type: pulseType, Nullable: false},
		{Name: "timestamp", Type: arrow.FixedWidthTypes.Timestamp_us, Nullable: false},
		{Name: "subframecount", Type: arrow.PrimitiveTypes.Uint64, Nullable: false},
		{Name: "channel_number", Type: arrow.PrimitiveTypes.Int16, Nullable: false},
		{Name: "is_secondary", Type: arrow.FixedWidthTypes.Boolean, Nullable: false},
	}, nil)

	alloc := memory.NewGoAllocator()
	if aw.builder != nil {
		aw.builder.Release()
	}
	aw.builder = array.NewRecordBuilder(alloc, aw.schema)
	return nil
}

type pauseWritingMessage struct {
	pause bool
}

func (aw *ArrowWriter) SetPauseState(paused bool) {
	aw.control <- pauseWritingMessage{pause: paused}
}

type startWritingMessage struct {
	filePattern string
	nsamples    int
	npresamples int
	runID       int
}

func (aw *ArrowWriter) StartWriting(filePattern string, nsamples int, npresamples int, runID int) {
	aw.control <- startWritingMessage{
		filePattern: filePattern,
		nsamples:    nsamples,
		npresamples: npresamples,
		runID:       runID,
	}
}

type stopWritingMessage struct{}

func (aw *ArrowWriter) StopWriting() {
	aw.control <- stopWritingMessage{}
}

type setExperimentState struct {
	state string
}

func (aw *ArrowWriter) SetExperimentState(state string) {
	aw.control <- setExperimentState{state: state}
}

// releaseArrowBuilder releases the Arrow RecordBuilder when this object is being freed.
func (aw *ArrowWriter) releaseArrowBuilder() {
	if aw.builder != nil {
		aw.builder.Release()
		aw.builder = nil
	}
}

// getSocketDir finds the appropriate user-owned runtime cache directory for the
// application named `appName`. It will live in /run/user/<UID>/ on normal linux,
// or on the os.UserCacheDir() for macOS or any Linux without a /run/ tmpfs.
// Use this to choose where the ZMQ ipc:// endpoint socket will live on the filesystem.
func getSocketDir(appName string) (string, error) {
	baseDir := os.Getenv("XDG_RUNTIME_DIR")

	// On Linux, check /run/user/<UID> directly if XDG_RUNTIME_DIR isn't exported
	if baseDir == "" && runtime.GOOS == "linux" {
		runUser := fmt.Sprintf("/run/user/%d", os.Getuid())
		if info, err := os.Stat(runUser); err == nil && info.IsDir() {
			baseDir = runUser
		}
	}

	// Fallback for macOS (~/Library/Caches) or Linux lacking /run/user/<UID> (~/.cache)
	if baseDir == "" {
		var err error
		baseDir, err = os.UserCacheDir()
		if err != nil {
			baseDir = os.TempDir()
		}
	}

	dir := filepath.Join(baseDir, appName)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func (aw *ArrowWriter) StartSocket() error {
	//  Socket to talk to clients
	hostname := fmt.Sprintf("tcp://*:%d", Ports.Arrow)
	pubSocket, err := zmq4.NewSocket(zmq4.PUB)
	if err != nil {
		return err
	}
	pubSocket.SetSndhwm(100)
	if err = pubSocket.Bind(hostname); err != nil {
		return err
	}
	socketdir, err := getSocketDir("dastard")
	if err != nil {
		return err
	}
	tmpfile := filepath.Join(socketdir, "dastard-feed.ipc")
	ipcEndpoint := fmt.Sprintf("ipc://%s", tmpfile)
	if err = pubSocket.Bind(ipcEndpoint); err != nil {
		return err
	}
	aw.socket = pubSocket
	return nil
}

func (aw *ArrowWriter) OpenFile() error {
	aw.firstFrameTime = time.Time{} // set to the zero-value time.

	aw.LastFilename = fmt.Sprintf(aw.FilenamePattern, encodeFileNumber(aw.NextFileNumber), "arrows_WAL")
	fp, err := os.Create(aw.LastFilename)
	if err != nil {
		aw.openFile = nil
		aw.writer = nil
		return err
	}
	cw := &countingFileWriter{file: fp}
	aw.openFile = cw
	aw.writer = ipc.NewWriter(cw, ipc.WithSchema(aw.schema))
	return err
}

func (aw *ArrowWriter) currentOpenFilename() *string {
	if !aw.isWriting || aw.isPaused || aw.openFile == nil || aw.LastFilename == "" {
		return nil
	}
	base := path.Base(aw.LastFilename)
	return &base
}

type zmqFrame0Meta struct {
	SourceName        string       `json:"source_name"`
	IsWriting         bool         `json:"is_writing"`
	OpenFile          *string      `json:"open_file"`
	RunID             *int         `json:"run_id"`
	ExperimentState   *string      `json:"state_label"`
	BatchSeq          uint64       `json:"batch_seq"`
	ChannelGroups     []GroupIndex `json:"channel_groups"`
	SamplesPerPulse   int          `json:"samples_per_pulse"`
	Presamples        int          `json:"presamples"`
	TimebaseS         float64      `json:"timebase_s"`
	VoltsPerArb       float64      `json:"volts_per_arb"`
	SubframeDivisions int          `json:"subframe_divisions"`
}

func (aw *ArrowWriter) ensureSampleLength(nsamples int) error {
	if nsamples <= 0 {
		return fmt.Errorf("nsamples must be positive, got %d", nsamples)
	}
	if aw.builder != nil && aw.schema != nil && aw.NSamples == nsamples {
		return nil
	}
	aw.NSamples = nsamples
	return aw.initArrowBuilder()
}

func (aw *ArrowWriter) buildRecordBatch(records []*DataRecord) (arrow.RecordBatch, bool) {
	if len(records) == 0 {
		return nil, false
	}

	sampleLen := len(records[0].data)
	presamples := records[0].presamples
	if err := aw.ensureSampleLength(sampleLen); err != nil {
		ProblemLogger.Println("cannot build Arrow record batch:", err)
		return nil, false
	}
	aw.NPresamples = presamples
	// Field 0: The parent FixedSizeList builder
	pulseListBldr := aw.builder.Field(0).(*array.FixedSizeListBuilder)
	// Field 0's Child: The underlying Uint16 value builder
	pulseValBldr := pulseListBldr.ValueBuilder().(*array.Uint16Builder)
	// All other fields are standard scalar builders
	tsBldr := aw.builder.Field(1).(*array.TimestampBuilder)
	sfcBldr := aw.builder.Field(2).(*array.Uint64Builder)
	cnumBldr := aw.builder.Field(3).(*array.Int16Builder)
	secBldr := aw.builder.Field(4).(*array.BooleanBuilder)

	for _, rec := range records {
		if len(rec.data) != sampleLen {
			ProblemLogger.Printf("skipping record with sample length %d != %d\n", len(rec.data), sampleLen)
			continue
		}
		pulseListBldr.Append(true)
		data := rawTypeToUint16(rec.data)
		pulseValBldr.AppendValues(data, nil)
		tsBldr.Append(arrow.Timestamp(rec.trigTime.UnixMicro()))
		sfcBldr.Append(uint64(rec.trigFrame) * 64)
		cnumBldr.Append(int16(rec.channelNumber))
		secBldr.Append(rec.secondary)
	}

	if pulseListBldr.Len() == 0 {
		return nil, false
	}
	return aw.builder.NewRecordBatch(), true
}

func serializeSingleBatchIPCStream(buf *bytes.Buffer, schema *arrow.Schema, rec arrow.RecordBatch) error {
	buf.Reset()
	w := ipc.NewWriter(buf, ipc.WithSchema(schema))
	if err := w.Write(rec); err != nil {
		_ = w.Close()
		return err
	}
	return w.Close()
}

func (aw *ArrowWriter) sendTwoFrameArrow(metaJSON, ipcBytes []byte) error {
	if aw.socket == nil {
		return nil
	}
	if _, err := aw.socket.SendBytes(metaJSON, zmq4.SNDMORE|zmq4.DONTWAIT); err != nil {
		return err
	}
	_, err := aw.socket.SendBytes(ipcBytes, zmq4.DONTWAIT)
	return err
}

func (aw *ArrowWriter) WriteRecords(records []*DataRecord) int {
	if len(records) == 0 || aw.writer == nil {
		return 0
	}
	if aw.firstFrameTime.IsZero() {
		aw.firstFrameTime = records[0].trigTime
	}

	rec, ok := aw.buildRecordBatch(records)
	if !ok {
		return 0
	}
	defer rec.Release()

	if err := aw.writer.Write(rec); err != nil {
		ProblemLogger.Printf("writing Arrow record batch with error: %v\n", err)
		return 0
	}
	return len(records)
}

func (aw *ArrowWriter) CloseFile() {
	if aw.writer != nil {
		aw.writer.Close()
		aw.writer = nil
	}
	if aw.openFile != nil {
		aw.openFile.Close()
		aw.openFile = nil
	}

	// rename file, replacing final _WAL with _timeorder
	newname := aw.LastFilename
	if idx := strings.LastIndex(aw.LastFilename, "_WAL"); idx != -1 {
		newname = aw.LastFilename[:idx] + "_timeorder" + aw.LastFilename[idx+len("_WAL"):]
	}
	os.Rename(aw.LastFilename, newname)
	aw.NextFileNumber++
}

func (aw *ArrowWriter) completeDirectory() {
	// Avoid writing COMPLETE in test code, where there's no pattern.
	if aw.FilenamePattern == "" {
		return
	}
	// Idiomatic way to create a file without leaving it open is os.WriteFile()
	dir := path.Dir(aw.FilenamePattern)
	indicatorPath := path.Join(dir, "COMPLETE")
	os.WriteFile(indicatorPath, []byte{}, 0666)
}

// UnifiedPublisher represents the object that collects pulse records from all channels to
// publish them in ways that merge all channels, such as a database or an all-channel Arrow file.
type UnifiedPublisher struct {
	RecordsChan chan []*DataRecord
	abort       chan struct{}
	ArrowWriter
}

func NewUniPub(source string, nchan int, chanGroups []GroupIndex, subframediv int, timebase time.Duration) *UnifiedPublisher {
	upub := &UnifiedPublisher{
		RecordsChan: make(chan []*DataRecord, 2*nchan),
		abort:       make(chan struct{}),
	}

	upub.SourceName = source
	upub.NChan = nchan
	upub.ChanGroups = chanGroups
	upub.SubframeDiv = subframediv
	upub.Frametime = timebase.Seconds()
	upub.control = make(chan any, 64)

	// By commenting out the upub.StartSocket(), we prevent writing all Arrows IPC packet data
	// on port Ports.Arrows (=base+5). As of Oct 11, 2026, we think this feature is inefficient,
	// confusing, and useless. Still, we'll leave the structure in place in case of future need.
	upub.StartSocket()
	return upub
}

func (upub *UnifiedPublisher) Stop() {
	upub.CloseFile()
	upub.completeDirectory()
	upub.isWriting = false
	upub.isPaused = false
}

// LastChannelComplete signals to the publisher that there are no more channels to wait for,
// and it's time to publish the collected data.
func (upub *UnifiedPublisher) LastChannelComplete() {
	upub.RecordsChan <- nil
}

func encodeFileNumber(n int) string {
	return fmt.Sprintf("all_pulses_%3.3d", n)
}

type zmqPublishState struct {
	ipcBuf   bytes.Buffer
	jsonBuf  bytes.Buffer
	batchSeq uint64
	meta     zmqFrame0Meta
}

// PublishLoop is the UnifiedPublisher's long-running goroutine.
// It collects records from all channels into a single slice of *DataRecord,
// and publishes them together when a nil slice arrives (caused by the DataSource calling
// upub.LastChannelComplete() to indicate all channels have been checked).
// When data writing is stopped, the abort channel will be closed, and this routine will exit.
func (upub *UnifiedPublisher) PublishLoop() {
	defer upub.releaseArrowBuilder()

	// Want to collect records for ARROWFILETICK (1 second), then dump one bunch to disk.
	// This bunch time is a compromise: don't write to disk too frequently and keep bunches from
	// being small and inefficient, but also don't put many minutes of data at risk of loss.
	diskTicker := time.NewTicker(ARROWFILETICK)
	defer diskTicker.Stop()

	// Want to publish records to ZMQ at a different (slightly higher) rate: once per ARROWZMQTICK
	zmqTicker := time.NewTicker(ARROWZMQTICK)
	defer zmqTicker.Stop()

	// Make empty slices of reasonable (?) initial capacity to hold the *DataRecord values
	pendingZmq := make([]*DataRecord, 0, 256)
	pendingDisk := make([]*DataRecord, 0, 1024)
	zmqState := &zmqPublishState{
		meta: zmqFrame0Meta{
			SourceName:        upub.SourceName,
			ChannelGroups:     upub.ChanGroups,
			SamplesPerPulse:   upub.NSamples,
			Presamples:        upub.NPresamples,
			TimebaseS:         upub.Frametime,
			VoltsPerArb:       1e-5,
			SubframeDivisions: upub.SubframeDiv,
		},
	}

	for {
		select {
		case <-upub.abort:
			upub.flushZmq(&pendingZmq, zmqState)
			upub.flushDisk(&pendingDisk)
			upub.Stop()
			return
		case <-zmqTicker.C:
			upub.flushZmq(&pendingZmq, zmqState)
		case <-diskTicker.C:
			upub.flushDisk(&pendingDisk)
		case msg := <-upub.control:
			upub.handleControlMessage(msg, &pendingDisk)
		case records := <-upub.RecordsChan:
			if records == nil {
				continue
			}
			pendingZmq = append(pendingZmq, records...)
			if upub.isWriting && !upub.isPaused {
				pendingDisk = append(pendingDisk, records...)
			}
		}
	}
}

func (upub *UnifiedPublisher) flushZmq(pending *[]*DataRecord, st *zmqPublishState) {
	if len(*pending) == 0 {
		return
	}

	rec, ok := upub.buildRecordBatch(*pending)
	*pending = (*pending)[:0]
	if !ok {
		return
	}

	if err := serializeSingleBatchIPCStream(&st.ipcBuf, upub.schema, rec); err != nil {
		rec.Release()
		ProblemLogger.Println("arrow ipc serialize error for zmq:", err)
		return
	}
	rec.Release()

	st.meta.IsWriting = upub.isWriting && !upub.isPaused
	st.meta.OpenFile = upub.currentOpenFilename()
	st.meta.RunID = upub.runID
	st.meta.SamplesPerPulse = upub.NSamples
	st.meta.Presamples = upub.NPresamples
	st.meta.TimebaseS = upub.Frametime
	st.meta.SubframeDivisions = upub.SubframeDiv
	st.meta.ExperimentState = upub.experimentState
	st.meta.BatchSeq = st.batchSeq
	st.batchSeq++

	st.jsonBuf.Reset()
	enc := json.NewEncoder(&st.jsonBuf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(st.meta); err != nil {
		ProblemLogger.Println("zmq metadata json encode error:", err)
		return
	}
	metaBytes := bytes.TrimSuffix(st.jsonBuf.Bytes(), []byte("\n"))

	if err := upub.sendTwoFrameArrow(metaBytes, st.ipcBuf.Bytes()); err != nil {
		ProblemLogger.Println("zmq send error publishing arrow batch:", err)
	}
}

func (upub *UnifiedPublisher) flushDisk(pending *[]*DataRecord) {
	if len(*pending) == 0 {
		return
	}
	// Sort by channel number for more efficient analysis steps later
	// (use a stable sort--no changing the pre-existing time order for same-channel rows)
	slices.SortStableFunc(*pending, func(a, b *DataRecord) int {
		return cmp.Compare(a.channelNumber, b.channelNumber)
	})
	upub.writeData(*pending)
	*pending = (*pending)[:0]
}

func (upub *UnifiedPublisher) handleControlMessage(msg any, pendingDisk *[]*DataRecord) {
	switch v := msg.(type) {
	case startWritingMessage:
		runID := v.runID
		upub.runID = &runID
		upub.FilenamePattern = v.filePattern
		upub.NSamples = v.nsamples
		upub.NPresamples = v.npresamples
		if err := upub.initArrowBuilder(); err != nil {
			ProblemLogger.Println("failed to initialize ArrowWriter:", err)
		}
		upub.OpenFile()
		upub.isWriting = true
		upub.isPaused = false
	case stopWritingMessage:
		upub.flushDisk(pendingDisk)
		upub.CloseFile()
		upub.completeDirectory()
		upub.isWriting = false
		upub.isPaused = false
		upub.runID = nil
	case pauseWritingMessage:
		upub.isPaused = v.pause
	case setExperimentState:
		state := v.state
		upub.experimentState = &state
	}
}

// Publish the slice of data collected from all channels.
// Write them to a single Apache Arrow file, first checking whether it's time to rotate file numbers.
func (upub *UnifiedPublisher) writeData(records []*DataRecord) {

	// Rotate to the next file whenever:
	// a) The file exceeds the max allowed size, or
	// b) The next record to be written occurs too long after the first one in the file.
	rotateSize := upub.openFile != nil && upub.openFile.bytesWritten >= ARROWMAXFILESIZE
	rotateTime := (!upub.firstFrameTime.IsZero() && records[0].trigTime.Sub(upub.firstFrameTime) > ARROWFILETIME)
	if rotateSize || rotateTime {
		upub.RotateFile()
	}
	upub.WriteRecords(records)
}

func (upub *UnifiedPublisher) RotateFile() {
	upub.CloseFile()
	upub.OpenFile()
}
