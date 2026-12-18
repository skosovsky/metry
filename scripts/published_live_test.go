//go:build live

package scripts_test

import "testing"

func TestLivePublishedBaseline(t *testing.T) {
	// Arrange. This version and its fixtures are one immutable unit.
	env := consumerEnvironment(t, "")
	// Act / Assert.
	consumeMapping(t, env, publishedVersion, "")
}
