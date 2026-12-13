package green_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lukaszraczylo/agent-collab/internal/green"
)

const (
	tree = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tip  = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func gates(t *testing.T) string {
	t.Helper()
	return green.GatesHash([]string{"make test", "make e2e"})
}

func TestGatesHash(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		a, b []string
		same bool
	}{
		{"same list", []string{"a", "b"}, []string{"a", "b"}, true},
		{"order matters", []string{"a", "b"}, []string{"b", "a"}, false},
		{"extra gate", []string{"a"}, []string{"a", "b"}, false},
		{"newline in one gate equals two gates", []string{"a\nb"}, []string{"a", "b"}, true},
		{"empty lists agree", nil, []string{}, true},
		{"one empty gate equals no gates", []string{""}, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, b := green.GatesHash(tc.a), green.GatesHash(tc.b)
			assert.Len(t, a, 16)
			assert.Equal(t, tc.same, a == b)
		})
	}
}

func TestKeyEquality(t *testing.T) {
	t.Parallel()
	base := green.Key{Tree: tree, BaseTip: tip, Gates: "0123456789abcdef"}
	tests := []struct {
		mut  func(*green.Key)
		name string
		same bool
	}{
		{func(*green.Key) {}, "identical", true},
		{func(k *green.Key) { k.Tree = strings.Repeat("c", 40) }, "tree differs", false},
		{func(k *green.Key) { k.BaseTip = strings.Repeat("c", 40) }, "base tip differs", false},
		{func(k *green.Key) { k.Gates = "fedcba9876543210" }, "gates differ", false},
	}
	s := green.Open(t.TempDir())
	require.NoError(t, s.Write(base, green.Record{Task: "t", Head: tree, Phase: green.PhaseVerify}))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			k := base
			tc.mut(&k)
			has, err := s.Has(k)
			require.NoError(t, err)
			assert.Equal(t, tc.same, has)
			assert.Equal(t, tc.same, k == base)
		})
	}
}

func TestKeyValidation(t *testing.T) {
	t.Parallel()
	s := green.Open(t.TempDir())
	good := green.Key{Tree: tree, BaseTip: tip, Gates: "0123456789abcdef"}
	tests := []struct {
		name string
		key  green.Key
	}{
		{"empty tree", green.Key{BaseTip: tip, Gates: good.Gates}},
		{"empty base tip", green.Key{Tree: tree, Gates: good.Gates}},
		{"empty gates", green.Key{Tree: tree, BaseTip: tip}},
		{"path in tree", green.Key{Tree: "../x", BaseTip: tip, Gates: good.Gates}},
		{"separator in base tip", green.Key{Tree: tree, BaseTip: "a/b", Gates: good.Gates}},
		{"uppercase gates", green.Key{Tree: tree, BaseTip: tip, Gates: "ABC"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Has(tc.key)
			require.ErrorIs(t, err, green.ErrInvalidKey)
			require.ErrorIs(t, s.Write(tc.key, green.Record{}), green.ErrInvalidKey)
		})
	}
}

func TestWriteAndRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := green.Open(dir)
	k := green.Key{Tree: tree, BaseTip: tip, Gates: gates(t)}

	has, err := s.Has(k)
	require.NoError(t, err)
	assert.False(t, has, "a fresh store has no record")

	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	require.NoError(t, s.Write(k, green.Record{Task: "a", Head: "h1", Phase: green.PhaseLand, At: at}))
	has, err = s.Has(k)
	require.NoError(t, err)
	assert.True(t, has)

	rec, ok, err := s.Read(k)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, green.Record{Task: "a", Head: "h1", Phase: green.PhaseLand, At: at}, rec)

	t.Run("file name is the key", func(t *testing.T) {
		entries, err := os.ReadDir(filepath.Join(dir, "collab", "green"))
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, tree+"-"+tip+"-"+k.Gates, entries[0].Name())
	})
	t.Run("write twice replaces", func(t *testing.T) {
		require.NoError(t, s.Write(k, green.Record{Task: "b", Phase: green.PhaseVerify}))
		rec, _, err := s.Read(k)
		require.NoError(t, err)
		assert.Equal(t, "b", rec.Task)
	})
	t.Run("leaves no temp files", func(t *testing.T) {
		entries, err := os.ReadDir(filepath.Join(dir, "collab", "green"))
		require.NoError(t, err)
		assert.Len(t, entries, 1)
	})
}

func TestReadCorruptRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := green.Open(dir)
	k := green.Key{Tree: tree, BaseTip: tip, Gates: gates(t)}
	require.NoError(t, s.Write(k, green.Record{Task: "a"}))
	path := filepath.Join(dir, "collab", "green", tree+"-"+tip+"-"+k.Gates)
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	_, _, err := s.Read(k)
	require.Error(t, err)
	has, err := s.Has(k)
	require.NoError(t, err)
	assert.True(t, has, "Has checks the file, not its body")
}

func TestPrune(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := green.Open(dir)
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	mk := func(c string) green.Key {
		return green.Key{Tree: strings.Repeat(c, 40), BaseTip: tip, Gates: gates(t)}
	}
	ages := map[string]time.Duration{
		"1": green.MaxAge + time.Hour,
		"2": green.MaxAge - time.Hour,
		"3": 0,
		"4": 30 * 24 * time.Hour,
	}
	for c, age := range ages {
		require.NoError(t, s.Write(mk(c), green.Record{Task: c}))
		old := now.Add(-age)
		path := filepath.Join(dir, "collab", "green", mk(c).Tree+"-"+tip+"-"+gates(t))
		require.NoError(t, os.Chtimes(path, old, old))
	}
	s.Prune(now)
	for c, age := range ages {
		has, err := s.Has(mk(c))
		require.NoError(t, err)
		assert.Equal(t, age < green.MaxAge, has, "record %s aged %s", c, age)
	}
}

func TestPruneMissingDir(t *testing.T) {
	t.Parallel()
	green.Open(filepath.Join(t.TempDir(), "absent")).Prune(time.Now())
}

func TestGateEnv(t *testing.T) {
	t.Parallel()
	env := green.GateEnv(green.PhaseAhead, "task1", "tip1", "head1")
	assert.Equal(t, []string{
		"COLLAB_PHASE=verify-ahead", "COLLAB_TASK=task1", "COLLAB_BASE_TIP=tip1", "COLLAB_HEAD=head1",
	}, env)
}

func TestMissReason(t *testing.T) {
	t.Parallel()
	hash := gates(t)
	other := green.GatesHash([]string{"make lint"})
	otherTree := strings.Repeat("c", 40)
	otherTip := strings.Repeat("d", 40)
	key := green.Key{Tree: tree, BaseTip: tip, Gates: hash}
	tests := []struct {
		name  string
		want  string
		store []green.Key
	}{
		{name: "empty store", want: green.MissNoRecord},
		{name: "other tree only", want: green.MissNoRecord, store: []green.Key{{Tree: otherTree, BaseTip: tip, Gates: hash}}},
		{name: "same tree and gates, other tip", want: green.MissBaseMoved, store: []green.Key{{Tree: tree, BaseTip: otherTip, Gates: hash}}},
		{name: "same tree and tip, other gates", want: green.MissGatesChanged, store: []green.Key{{Tree: tree, BaseTip: tip, Gates: other}}},
		{name: "same tree, tip and gates both differ", want: green.MissBaseMoved, store: []green.Key{{Tree: tree, BaseTip: otherTip, Gates: other}}},
		{name: "gates changed wins over base moved", want: green.MissGatesChanged, store: []green.Key{
			{Tree: tree, BaseTip: otherTip, Gates: hash}, {Tree: tree, BaseTip: tip, Gates: other},
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := green.Open(t.TempDir())
			for _, k := range tc.store {
				require.NoError(t, s.Write(k, green.Record{At: time.Now(), Task: "a"}))
			}
			got, err := s.MissReason(key)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
	t.Run("invalid key", func(t *testing.T) {
		t.Parallel()
		_, err := green.Open(t.TempDir()).MissReason(green.Key{Tree: "zz"})
		require.ErrorIs(t, err, green.ErrInvalidKey)
	})
}
