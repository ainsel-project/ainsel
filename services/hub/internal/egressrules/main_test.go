package egressrules

import (
	"os"
	"testing"

	"github.com/ainsel-project/ainsel/services/hub/internal/dbtest"
)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }
