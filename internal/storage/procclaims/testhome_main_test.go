package procclaims_test

import (
	"testing"

	"hostctl/internal/testhome"
)

// TestMain runs this package's tests against a throwaway HOME; see testhome.
func TestMain(m *testing.M) { testhome.Main(m) }
