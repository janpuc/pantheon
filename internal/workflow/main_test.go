package workflow

import (
	"os"
	"testing"

	"github.com/janpuc/pantheon/internal/brain"
	"github.com/janpuc/pantheon/internal/testdb"
)

func TestMain(m *testing.M) {
	testdb.Install(brain.SetTestDSNRewrite)
	os.Exit(m.Run())
}
