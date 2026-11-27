package wire

import (
	"os"
	"testing"

	"example.com/quay/internal/teststub"
)

func TestMain(m *testing.M) {
	os.Exit(teststub.RunWithRejectingProxy(m.Run))
}
