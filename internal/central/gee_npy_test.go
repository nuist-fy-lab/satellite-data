package central

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/nuist-fy-lab/satellite-data/internal/era5daily"
	"golang.org/x/oauth2"
)

func testNPYHeader(version byte, dict string) string {
	n := 10
	if version != 1 {
		n = 12
	}
	prefix := make([]byte, n)
	copy(prefix, "\x93NUMPY")
	prefix[6] = version
	header := dict + strings.Repeat(" ", 63-(len(dict)+n)%64) + "\n"
	binary.LittleEndian.PutUint16(prefix[8:], uint16(len(header)))
	return string(prefix) + header
}

func testGEERaster() string {
	return testNPYHeader(1, `{'descr': [('boundary_layer_height', '<f4'), ('boundary_layer_height_valid', '<f4')], 'fortran_order': False, 'shape': (721, 1440), }`) + strings.Repeat("\x00", geeWidth*geeHeight*8)
}

func TestGEENPYPressure(t *testing.T) {
	for _, version := range []byte{1, 2, 3} {
		header := testNPYHeader(version, `{'shape': (721,1440), 'fortran_order': False, 'descr': [('q_500hPa','<f4'),('q_850hPa','<f4'),('q_500hPa_valid','|u1'),('q_850hPa_valid','|u1')]}`)
		n, err := geeNPYSize(strings.NewReader(header), []string{"q_500hPa", "q_850hPa"}, geeHeight)
		if err != nil || n != int64(len(header)+geeWidth*geeHeight*10) {
			t.Fatal(version, n, err)
		}
	}
}

type failedGEEWriter struct{}

func (failedGEEWriter) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestGEERasterValidation(t *testing.T) {
	data := testGEERaster()
	bands := []string{"boundary_layer_height"}
	file := filepath.Join(t.TempDir(), "00.npy")
	for _, tc := range []struct {
		body string
		want error
	}{
		{data[:len(data)-1], errGEEIncomplete}, {data + "x", errGEEExcess}, {data[:7], errGEEIncomplete},
		{strings.Replace(data[:256], "721", "480", 1), errGEEShape}, {strings.Replace(data[:256], "<f4", "|O8", 1), errGEEDtype}, {strings.Replace(data[:256], "valid", "other", 1), errGEEBands}, {strings.Replace(data[:256], "NUMPY", "ERROR", 1), errGEEPayload},
	} {
		var e era5daily.GEEFailure
		if got := saveGEERaster(strings.NewReader(tc.body), file, bands, geeHeight, &e, io.Discard); got != tc.want {
			t.Fatalf("got %v want %v", got, tc.want)
		}
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatal("partial file retained")
		}
		if tc.want == errGEEIncomplete && len(tc.body) > 10 && (e.Received != int64(len(data)-1) || e.Expected != int64(len(data))) {
			t.Fatal(e)
		}
	}
	if err := copyGEERaster(strings.NewReader(data), failedGEEWriter{}, bands, geeHeight, new(era5daily.GEEFailure), io.Discard); err != errGEEWrite {
		t.Fatal(err)
	}
	if err := copyGEERaster(io.MultiReader(strings.NewReader(data), strings.NewReader(strings.Repeat("x", geeMaxBytes))), io.Discard, bands, geeHeight, new(era5daily.GEEFailure), io.Discard); err != errGEETooLarge {
		t.Fatal(err)
	}
}

func TestGEETransportDetails(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{{syscall.ECONNRESET, "connection_reset"}, {&net.DNSError{Err: "private"}, "dns"}, {errors.New("tls: private"), "tls"}, {&net.OpError{Op: "proxyconnect", Err: errors.New("private")}, "proxy_connect"}, {os.ErrDeadlineExceeded, "timeout"}} {
		var e era5daily.GEEFailure
		err := geeTransportError(&url.Error{URL: "private", Err: tc.err}, &e)
		if e.Detail != tc.code || strings.Contains(err.Error(), "private") {
			t.Fatal(e, err)
		}
	}
}

func TestGEEBodyFailureCooldown(t *testing.T) {
	t.Setenv("SATELLITE_GEE_PROXIES", "socks5://127.0.0.1:17981,socks5://127.0.0.1:17982")
	s := NewService(nil)
	data := testGEERaster()
	s.clientFactory = func(proxy *url.URL) *http.Client {
		return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			res := reply(200, "invalid data")
			if proxy.Port() == "17981" {
				res.Body = io.NopCloser(io.MultiReader(strings.NewReader(data[:300]), iotest.ErrReader(io.ErrUnexpectedEOF)))
			}
			return res, nil
		})}
	}
	batch := era5daily.Batch{Variable: era5daily.Variables[0], Levels: []int{0}, Hours: []int{0}}
	progress, done := new(era5daily.Runtime).StartGEE(1, 2, batch)
	defer done()
	for i, want := range []error{errGEENetwork, errGEEPayload} {
		var e era5daily.GEEFailure
		status, route, err := s.requestERA5Hour(t.Context(), "fixture", &oauth2.Token{}, time.Time{}, batch, t.TempDir(), progress, &e)
		if status != 200 || err != want {
			t.Fatal(status, route, err)
		}
		if i == 0 && (e.Detail != "unexpected_eof" || e.Received != 300 || e.Expected != int64(len(data))) {
			t.Fatal(e)
		}
	}
	routes := s.geeEgress.Snapshot()
	if !routes[0].Blocked || routes[1].Blocked {
		t.Fatal("incorrect route cooldown")
	}
}
