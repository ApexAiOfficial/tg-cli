package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNewStoryDeleteResult(t *testing.T) {
	res := newStoryDeleteResult("me", []int{2, 3, 9}, []int{2, 3})
	require.Equal(t, []int{2, 3}, res.Deleted)
	require.Equal(t, []int{9}, res.NotFound)

	res = newStoryDeleteResult("me", []int{4}, nil)
	require.Equal(t, []int{}, res.Deleted)
	require.Equal(t, []int{4}, res.NotFound)

	var b bytes.Buffer
	require.NoError(t, newStoryDeleteResult("me", []int{2}, []int{2}).MarshalText(&b))
	require.Equal(t, "deleted 1 stories from me [2]\n", b.String())
}

func TestStoryDeleteNeedsYes(t *testing.T) {
	a := &app{}
	cmd := a.newStoryDeleteCmd()
	cmd.SetArgs([]string{"2"})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	err := cmd.Execute()
	require.ErrorContains(t, err, "refusing to delete without --yes")
}
