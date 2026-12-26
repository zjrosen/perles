package proctree_test

import (
	"os"
	"testing"

	"github.com/zjrosen/perles/internal/orchestration/internal/fakecli/fakeclitest"
)

// TestMain removes the fakecli build once the tests have run.
func TestMain(m *testing.M) {
	os.Exit(fakeclitest.Run(m))
}
