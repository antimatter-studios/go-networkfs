package onedrive

import (
	"testing"

	"github.com/antimatter-studios/go-networkfs/internal/streamtest"
)

func TestOperationsAreObserved(t *testing.T) { streamtest.HTTPObserver(t, remountServer) }
