package seller

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestPublisher_NoRelaysIsNoOp(t *testing.T) {
	assert.NoError(t, (Publisher{}).RunOnce(context.Background(), time.Now()))
}
