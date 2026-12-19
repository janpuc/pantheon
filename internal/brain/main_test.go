package brain

import (
	"os"
	"testing"

	"github.com/janpuc/pantheon/internal/testdb"
)

func TestMain(m *testing.M) {
	testdb.Install(SetTestDSNRewrite)
	os.Exit(m.Run())
}
