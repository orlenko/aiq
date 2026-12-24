package main

import (
	"testing"

	"github.com/orlenko/aiq/internal/pool"
	"github.com/orlenko/aiq/internal/testenv"
)

func TestMain(m *testing.M) {
	// The process keeps the first answer, and on macOS a test with a PATH of
	// its own would get one that the aiq processes other tests start do not.
	pool.Hostname()
	testenv.Main(m)
}
