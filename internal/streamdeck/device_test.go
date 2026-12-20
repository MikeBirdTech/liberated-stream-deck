package streamdeck

import (
	"errors"
	"image"
	"testing"
	"time"

	"github.com/sstallion/go-hid"
)

func TestCloseIsIdempotentAndOperationsReturnErrClosed(t *testing.T) {
	fake := &fakeHIDDevice{}
	deck := newPlus(fake)
	if err := deck.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := deck.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if fake.closeCalls != 1 {
		t.Fatalf("underlying close calls = %d, want 1", fake.closeCalls)
	}

	if _, err := deck.Info(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Info error = %v, want ErrClosed", err)
	}
	if _, err := deck.ReadEvents(time.Millisecond); !errors.Is(err, ErrClosed) {
		t.Fatalf("ReadEvents error = %v, want ErrClosed", err)
	}
	if err := deck.SetBrightness(70); !errors.Is(err, ErrClosed) {
		t.Fatalf("SetBrightness error = %v, want ErrClosed", err)
	}
	key := image.NewNRGBA(image.Rect(0, 0, KeyImageWidth, KeyImageHeight))
	if err := deck.SetKeyImage(0, key); !errors.Is(err, ErrClosed) {
		t.Fatalf("SetKeyImage error = %v, want ErrClosed", err)
	}
	lcd := image.NewNRGBA(image.Rect(0, 0, LCDImageWidth, LCDImageHeight))
	if err := deck.SetLCDImage(lcd); !errors.Is(err, ErrClosed) {
		t.Fatalf("SetLCDImage error = %v, want ErrClosed", err)
	}
	region := image.NewNRGBA(image.Rect(0, 0, 20, 10))
	if err := deck.SetPartialWindowImage(0, 0, region); !errors.Is(err, ErrClosed) {
		t.Fatalf("SetPartialWindowImage error = %v, want ErrClosed", err)
	}
	if err := deck.ShowLogo(); !errors.Is(err, ErrClosed) {
		t.Fatalf("ShowLogo error = %v, want ErrClosed", err)
	}
	if err := deck.FillLCD(1, 2, 3); !errors.Is(err, ErrClosed) {
		t.Fatalf("FillLCD error = %v, want ErrClosed", err)
	}
	if err := deck.FillKey(0, 1, 2, 3); !errors.Is(err, ErrClosed) {
		t.Fatalf("FillKey error = %v, want ErrClosed", err)
	}
	if err := deck.SetSleepDuration(60); !errors.Is(err, ErrClosed) {
		t.Fatalf("SetSleepDuration error = %v, want ErrClosed", err)
	}
}

func TestReadEventsRejectsNegativeTimeout(t *testing.T) {
	deck := newPlus(&fakeHIDDevice{})
	if _, err := deck.ReadEvents(-time.Millisecond); err == nil {
		t.Fatal("negative timeout returned nil error")
	}
}

func TestTransportFailuresMatchErrIO(t *testing.T) {
	cause := errors.New("I/O Timeout")
	key := image.NewNRGBA(image.Rect(0, 0, KeyImageWidth, KeyImageHeight))

	_, infoErr := newPlus(&fakeHIDDevice{infoErr: cause}).Info()
	_, readErr := newPlus(&fakeHIDDevice{readErr: cause}).ReadEvents(time.Millisecond)
	for name, err := range map[string]error{
		"device info":         infoErr,
		"input read":          readErr,
		"short feature write": newPlus(&fakeHIDDevice{shortFeatureWrite: true}).SetBrightness(70),
		"short output write":  newPlus(&fakeHIDDevice{shortWrite: true}).SetKeyImage(0, key),
		"Mini feature write":  newMini(&fakeHIDDevice{shortFeatureWrite: true}).SetBrightness(70),
	} {
		if !errors.Is(err, ErrIO) {
			t.Errorf("%s error = %v, want it to match ErrIO", name, err)
		}
	}
	// The mark changes neither the text nor the wrapped cause.
	if !errors.Is(infoErr, cause) || infoErr.Error() != "get Stream Deck Plus device info: I/O Timeout" {
		t.Errorf("device info error = %q, want the cause wrapped under its usual text", infoErr)
	}
}

func TestRequestAndStateFailuresDoNotMatchErrIO(t *testing.T) {
	key := image.NewNRGBA(image.Rect(0, 0, KeyImageWidth, KeyImageHeight))
	closed := newPlus(&fakeHIDDevice{})
	if err := closed.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_, timeoutErr := newPlus(&fakeHIDDevice{readErr: hid.ErrTimeout}).ReadEvents(time.Millisecond)
	for name, err := range map[string]error{
		"brightness out of range": newPlus(&fakeHIDDevice{}).SetBrightness(150),
		"key index out of range":  newPlus(&fakeHIDDevice{}).SetKeyImage(KeyCount, key),
		"closed device":           closed.SetBrightness(70),
		"read timeout":            timeoutErr,
	} {
		if err == nil {
			t.Errorf("%s returned nil error", name)
		} else if errors.Is(err, ErrIO) {
			t.Errorf("%s error = %v, must not match ErrIO", name, err)
		}
	}
}
