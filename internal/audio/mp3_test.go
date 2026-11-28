package audio

import (
	"bytes"
	"image"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"testing"

	ffmpeg "github.com/linuxmatters/ffmpeg-statigo"
	"github.com/linuxmatters/ffmpeg-statigo/av"
)

const rate = 24000

func sine(n int) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(8000 * math.Sin(2*math.Pi*440*float64(i)/rate))
	}
	return out
}

func TestMP3WriterProducesDecodableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.mp3")

	w, err := NewMP3Writer(path, rate, 64, Tags{"title": "Grüße aus Köln", "artist": "Test"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	samples := sine(3 * rate)
	for len(samples) > 0 {
		n := min(len(samples), 1000)
		if err := w.Write(samples[:n]); err != nil {
			t.Fatal(err)
		}
		samples = samples[n:]
	}
	w.Flush()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() < 20_000 || fi.Size() > 40_000 {
		t.Fatalf("unexpected file size %d", fi.Size())
	}

	in, err := av.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	st, err := in.BestStream(ffmpeg.AVMediaTypeAudio)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Codecpar().SampleRate(); got != rate {
		t.Errorf("sample rate = %d, want %d", got, rate)
	}
	dur := float64(in.Raw().Duration()) / float64(ffmpeg.AVTimeBase)
	if math.Abs(dur-3) > 0.2 {
		t.Errorf("duration = %.2fs, want about 3s", dur)
	}

	key := ffmpeg.ToCStr("title")
	defer key.Free()
	entry := ffmpeg.AVDictGet(in.Raw().Metadata(), key, nil, 0)
	if entry == nil || entry.Value().String() != "Grüße aus Köln" {
		t.Errorf("title tag missing or wrong")
	}
}

func TestMP3WriterAbortRemovesNothingButFreesResources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "abort.mp3")
	w, err := NewMP3Writer(path, rate, 64, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(sine(5000)); err != nil {
		t.Fatal(err)
	}
	w.Abort()
	if err := w.Write(sine(10)); err == nil {
		t.Fatal("write after abort should fail")
	}
}

func TestMP3WriterEmbedsCover(t *testing.T) {
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 40, 20))
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	cover := buf.Bytes()

	path := filepath.Join(t.TempDir(), "cover.mp3")
	w, err := NewMP3Writer(path, rate, 64, Tags{"title": "With cover"}, cover)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(sine(24000)); err != nil {
		t.Fatal(err)
	}
	w.Flush()
	if fi, _ := os.Stat(path); fi == nil || fi.Size() < int64(len(cover))+2000 {
		t.Fatalf("audio not flushed to disk before close: %d bytes", fi.Size())
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	in, err := av.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := in.BestStream(ffmpeg.AVMediaTypeAudio); err != nil {
		t.Fatal(err)
	}
	found := false
	for i := range int(in.NbStreams()) {
		st := in.Streams().Get(uintptr(i))
		if st.Disposition()&ffmpeg.AVDispositionAttachedPic != 0 {
			found = true
			if got := st.AttachedPic().Size(); got != len(cover) {
				t.Errorf("cover size = %d, want %d", got, len(cover))
			}
		}
	}
	if !found {
		t.Fatal("no attached picture in output")
	}
}

func TestMP3WriterRejectsBadCoverWithoutPanic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.mp3")
	if _, err := NewMP3Writer(path, rate, 64, nil, []byte("not a jpeg")); err == nil {
		t.Fatal("expected an error for an invalid cover")
	}
	if _, err := NewMP3Writer(path, 12345, 64, nil, nil); err == nil {
		t.Fatal("expected an error for an unsupported sample rate")
	}
}
