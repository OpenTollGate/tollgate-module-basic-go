package main

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestReputationDBPath(t *testing.T) {
	t.Setenv("TOLLGATE_TEST_CONFIG_DIR", "/tmp/tollgate-test-config")
	assert.Equal(t, filepath.Join("/tmp/tollgate-test-config", "reputation.db"), reputationDBPath())
}
