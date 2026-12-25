package core

import (
	"context"
	"strconv"
	"testing"

	"errors"
	"github.com/godwit-email/godwit/core/ai"
	"github.com/godwit-email/godwit/core/internal/testllm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"
)

func itoa(i int64) string { return strconv.FormatInt(i, 10) }

func modelSvc(t *testing.T) *Service {
	t.Helper()
	keyring.MockInit()
	s, err := New(context.Background(), Options{DataDir: t.TempDir()})
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

// storedKey is the key in the keychain entry service id's row names.
func storedKey(t *testing.T, s *Service, id int64) string {
	t.Helper()
	m, err := s.modelServiceBy(t.Context(), "id = ?", id)
	require.NoError(t, err)
	k, err := s.modelKey(m)
	require.NoError(t, err)
	return k
}

func TestModelServiceCRUD(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	ms, err := s.AddModelService(bg, ModelServiceInput{Name: "or", Kind: "openai", BaseURL: "https://example.com/v1", APIKey: "k1", Models: []string{"m"}})
	require.NoError(t, err)
	assert.True(t, ms.HasKey)
	assert.EqualValues(t, 1, ms.Version)
	k, err := keyring.Get(keyringService, s.installID+"/model:"+itoa(ms.ID))
	require.NoError(t, err)
	assert.Equal(t, "k1", k)

	ms2, err := s.UpdateModelService(bg, ms.ID, ModelServiceInput{Name: "or", Kind: "openai", BaseURL: "https://example.com/v1", APIKey: "k2", Models: []string{"m", "n"}})
	require.NoError(t, err)
	assert.EqualValues(t, 2, ms2.Version)
	assert.Equal(t, "k2", storedKey(t, s, ms.ID))

	list, err := s.ListModelServices(bg)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, []string{"m", "n"}, list[0].Models)

	require.NoError(t, s.RemoveModelService(bg, ms.ID))
	_, err = keyring.Get(keyringService, s.modelKeyUser(ms.ID, 2))
	assert.ErrorIs(t, err, keyring.ErrNotFound)
	list, err = s.ListModelServices(bg)
	require.NoError(t, err)
	assert.Empty(t, list)
}

func TestUpdateKeepsKeyWhenEmpty(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	in := ModelServiceInput{Name: "a", Kind: "anthropic", BaseURL: "https://example.com", APIKey: "keep", Models: []string{"m"}}
	ms, err := s.AddModelService(bg, in)
	require.NoError(t, err)
	in.APIKey, in.Name = "", "b"
	ms, err = s.UpdateModelService(bg, ms.ID, in)
	require.NoError(t, err)
	assert.True(t, ms.HasKey)
	assert.Equal(t, "b", ms.Name)
	k, _ := keyring.Get(keyringService, s.installID+"/model:"+itoa(ms.ID))
	assert.Equal(t, "keep", k)
}

func TestFetchModelsBothKinds(t *testing.T) {
	for _, kind := range []string{"openai", "anthropic"} {
		t.Run(kind, func(t *testing.T) {
			s, bg := modelSvc(t), context.Background()
			srv := testllm.Start(t, kind)
			srv.SetModels("zeta", "alpha")
			srv.RequireKey("right")
			ms, err := s.AddModelService(bg, ModelServiceInput{Name: "x", Kind: kind, BaseURL: srv.URL, APIKey: "right", Models: []string{"saved"}})
			require.NoError(t, err)
			got, err := s.FetchModels(bg, ms.ID)
			require.NoError(t, err)
			assert.Equal(t, []string{"alpha", "zeta"}, got)
			_, err = s.TestCapability(bg, ms.ID, ms.Input(), CapGen)
			assert.NoError(t, err)
			list, err := s.ListModelServices(bg)
			require.NoError(t, err)
			require.NotEmpty(t, list)
			assert.Equal(t, []string{"saved"}, list[0].Models, "FetchModels must not save")

			bad, err := s.AddModelService(bg, ModelServiceInput{Name: "y", Kind: kind, BaseURL: srv.URL, APIKey: "wrong-key-123", Models: []string{"m"}})
			require.NoError(t, err)
			_, err = s.FetchModels(bg, bad.ID)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "wrong-key-123")
		})
	}
}

func TestFetchModelsAnthropicNoKey(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	srv := testllm.Start(t, "anthropic")
	srv.SetModels("m")
	ms, err := s.AddModelService(bg, ModelServiceInput{Name: "gw", Kind: "anthropic", BaseURL: srv.URL, Models: []string{"m"}})
	require.NoError(t, err)
	_, err = s.FetchModels(bg, ms.ID)
	require.NoError(t, err)
	h := srv.Headers()
	require.Len(t, h, 1)
	assert.Empty(t, h[0].Get("x-api-key"))
	assert.Empty(t, h[0].Get("Authorization"))
	assert.Equal(t, "2023-06-01", h[0].Get("anthropic-version"))
}

func TestModelServiceValidation(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	m := []string{"m"} // valid models, so errNoModels can't mask the case's own error
	for name, c := range map[string]struct {
		in   ModelServiceInput
		want string
	}{
		"empty name":   {ModelServiceInput{Name: "", Kind: "openai", BaseURL: "https://a.com", Models: m}, "service name must be non-empty"},
		"slash name":   {ModelServiceInput{Name: "a/b", Kind: "openai", BaseURL: "https://a.com", Models: m}, "service name must be non-empty"},
		"bad kind":     {ModelServiceInput{Name: "a", Kind: "gemini", BaseURL: "https://a.com", Models: m}, "invalid service kind"},
		"http remote":  {ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "http://a.com", Models: m}, "must use https"},
		"ftp":          {ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "ftp://localhost", Models: m}, "must use https"},
		"no host":      {ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "https://", Models: m}, "valid service address"},
		"anthropic no": {ModelServiceInput{Name: "a", Kind: "anthropic", BaseURL: "http://example.org:80", Models: m}, "must use https"},
		"userinfo":     {ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "https://user:pw@a.com", Models: m}, "without credentials"},
	} {
		_, err := s.AddModelService(bg, c.in)
		assert.ErrorContains(t, err, c.want, name)
	}
	for i, u := range []string{"http://localhost:11434/v1", "http://127.0.0.1:8080", "http://[::1]:9", "https://a.com"} {
		_, err := s.AddModelService(bg, ModelServiceInput{Name: "ok" + itoa(int64(i)), Kind: "openai", BaseURL: u, Models: []string{"m"}})
		assert.NoError(t, err, u)
	}
}

func TestParseModelRef(t *testing.T) {
	r, err := ai.ParseModelRef("or/anthropic/claude-x")
	require.NoError(t, err)
	assert.Equal(t, ai.ModelRef{Service: "or", Model: "anthropic/claude-x"}, r)
	for _, bad := range []string{"x", "/m", "s/", ""} {
		_, err := ai.ParseModelRef(bad)
		assert.Error(t, err, bad)
	}
}

func TestResolveModelErrors(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	_, err := s.resolveModel(bg, "")
	assert.ErrorIs(t, err, ErrAINotConfigured)

	_, err = s.resolveModel(bg, "nope/m")
	assert.ErrorIs(t, err, ErrModelServiceNotFound)
	assert.Contains(t, err.Error(), "nope")

	ms, err := s.AddModelService(bg, ModelServiceInput{Name: "svc", Kind: "openai", BaseURL: "https://a.com", APIKey: "kk", Models: []string{"m1"}})
	require.NoError(t, err)
	_, err = s.resolveModel(bg, "svc/m2")
	assert.ErrorIs(t, err, ErrModelNotFound)
	assert.Contains(t, err.Error(), "svc/m2")

	r, err := s.resolveModel(bg, "svc/m1")
	require.NoError(t, err)
	assert.Equal(t, ai.ResolvedModel{ServiceID: ms.ID, Version: 1, Kind: "openai", BaseURL: "https://a.com", Model: "m1", APIKey: "kk"}, r)

	st, _ := s.GetSettings(bg)
	st.DefaultModel = "svc/m1"
	_, err = s.SetSettings(bg, st)
	require.NoError(t, err)
	r, err = s.resolveModel(bg, "")
	require.NoError(t, err)
	assert.Equal(t, "m1", r.Model)
}

// A model the catalog lists resolves with its output limit, which an
// Anthropic run asks for as max_tokens (TestPiAnthropicMaxTokensIsTheModels).
func TestResolveModelOutputLimit(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	c, _, err := ai.ParseModelCatalog([]byte(`{"zhipuai": {"api": "https://open.bigmodel.cn/api/paas/v4", "models": {"glm-5.3-flash": {"name": "GLM-5.3-Flash", "limit": {"context": 1000000, "output": 131072}}}}}`))
	require.NoError(t, err)
	s.catalog.Store(c)
	_, err = s.AddModelService(bg, ModelServiceInput{Name: "bigmodel", Kind: "anthropic", BaseURL: "https://open.bigmodel.cn/api/anthropic", APIKey: "k", Models: []string{"glm-5.3-flash", "mine"}})
	require.NoError(t, err)
	m, err := s.resolveModel(bg, "bigmodel/glm-5.3-flash")
	require.NoError(t, err)
	assert.Equal(t, 131072, m.MaxOutput, "by its service's host")
	m, err = s.resolveModel(bg, "bigmodel/mine")
	require.NoError(t, err)
	assert.Zero(t, m.MaxOutput, "a model the catalog does not list")
}

func TestUpdateFailureKeepsCredentials(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	in := ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "https://a.com", APIKey: "old", Models: []string{"m"}}
	a, err := s.AddModelService(bg, in)
	require.NoError(t, err)
	in.Name = "b"
	_, err = s.AddModelService(bg, in)
	require.NoError(t, err)

	// duplicate name: error, key and version untouched
	dup := ModelServiceInput{Name: "b", Kind: "openai", BaseURL: "https://a.com", APIKey: "new"}
	_, err = s.UpdateModelService(bg, a.ID, dup)
	require.Error(t, err)
	k, _ := keyring.Get(keyringService, s.modelKeyUser(a.ID, 1))
	assert.Equal(t, "old", k)
	got, err := s.modelServiceBy(bg, "id = ?", a.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 1, got.Version)
	assert.Equal(t, "a", got.Name)

	// keychain write failure: row rolled back
	setFor(t, &keyringSet, func(svc, user, pw string) error { return errors.New("boom") })
	_, err = s.UpdateModelService(bg, a.ID, ModelServiceInput{Name: "c", Kind: "anthropic", BaseURL: "https://c.com", APIKey: "new", Models: []string{"z"}})
	require.Error(t, err)
	got, err = s.modelServiceBy(bg, "id = ?", a.ID)
	require.NoError(t, err)
	assert.Equal(t, ModelService{ID: a.ID, Name: "a", Kind: "openai", BaseURL: "https://a.com", Provider: ProviderOther, Slug: "a", Models: []string{"m"}, HasKey: true, Version: 1, keyVersion: 1}, got)
	k, _ = keyring.Get(keyringService, s.modelKeyUser(a.ID, 1))
	assert.Equal(t, "old", k)
}

func TestFetchModelsNoRedirectNoLeak(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = true
	}))
	t.Cleanup(other.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/models", http.StatusFound)
	}))
	t.Cleanup(redir.Close)
	ms, err := s.AddModelService(bg, ModelServiceInput{Name: "r", Kind: "openai", BaseURL: redir.URL, APIKey: "sekret-key", Models: []string{"m"}})
	require.NoError(t, err)
	_, err = s.FetchModels(bg, ms.ID)
	require.Error(t, err)
	assert.False(t, leaked, "redirect was followed")

	// a server echoing the key into an invalid Location header
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://%zz/"+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(bad.Close)
	ms, err = s.AddModelService(bg, ModelServiceInput{Name: "bad", Kind: "openai", BaseURL: bad.URL, APIKey: "sekret-key", Models: []string{"m"}})
	require.NoError(t, err)
	_, err = s.FetchModels(bg, ms.ID)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "sekret-key")
}

func TestListModelServicesSurvivesKeychainError(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	_, err := s.AddModelService(bg, ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "https://a.com", APIKey: "k", Models: []string{"m"}})
	require.NoError(t, err)
	setFor(t, &keyringGet, func(svc, user string) (string, error) { return "partial", errors.New("locked") })
	list, err := s.ListModelServices(bg)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.False(t, list[0].HasKey)
}

func TestUpdateSurvivesCancelDuringKeyWrite(t *testing.T) {
	s := modelSvc(t)
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, err := s.AddModelService(cctx, ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "https://a.com", APIKey: "old", Models: []string{"m"}})
	require.NoError(t, err)
	setFor(t, &keyringSet, func(svc, user, pw string) error {
		cancel()
		return keyring.Set(svc, user, pw)
	})
	got, err := s.UpdateModelService(cctx, a.ID, ModelServiceInput{Name: "a", Kind: "openai", BaseURL: "https://a.com", APIKey: "new", Models: []string{"m"}})
	require.NoError(t, err)
	assert.EqualValues(t, 2, got.Version)
	assert.Equal(t, "new", storedKey(t, s, a.ID))
}

func TestModelServiceTestGenerates(t *testing.T) {
	for _, kind := range []string{"openai", "openai-responses", "anthropic"} {
		t.Run(kind, func(t *testing.T) {
			s, bg := modelSvc(t), context.Background()
			srv := testllm.Start(t, kind)
			ms, err := s.AddModelService(bg, ModelServiceInput{Name: "x", Kind: kind, BaseURL: srv.URL, APIKey: "sekret-key-7", Models: []string{"m1"}})
			require.NoError(t, err)
			_, err = s.TestCapability(bg, ms.ID, ms.Input(), CapGen)
			require.NoError(t, err)
			reqs := srv.Requests()
			require.Len(t, reqs, 1, "a real generation")

			srv.Script(testllm.Turn{Status: 401})
			_, err = s.TestCapability(bg, ms.ID, ms.Input(), CapGen)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "sekret-key-7")
		})
	}
}

// Final review #1: a reader during an update gets the old service with the
// old key or the new one with the new key, never a mix.
func TestModelKeyNeverPairsAcrossUpdate(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	a, b := testllm.Start(t, "openai"), testllm.Start(t, "openai")
	a.SetModels("m")
	b.SetModels("m")
	ms, err := s.AddModelService(bg, ModelServiceInput{Name: "x", Kind: "openai", BaseURL: a.URL, APIKey: "key-A-123456", Models: []string{"m"}})
	require.NoError(t, err)

	paused, release := make(chan struct{}), make(chan struct{})
	setFor(t, &keyringSet, func(svc, user, pw string) error {
		close(paused)
		<-release
		return keyring.Set(svc, user, pw)
	})
	updated := make(chan error, 1)
	go func() {
		_, err := s.UpdateModelService(bg, ms.ID, ModelServiceInput{Name: "x", Kind: "openai", BaseURL: b.URL, APIKey: "key-B-654321", Models: []string{"m"}})
		updated <- err
	}()
	<-paused
	type pair struct{ url, key string }
	got := make(chan pair, 1)
	fetched := make(chan error, 1)
	go func() {
		_, err := s.FetchModels(bg, ms.ID)
		fetched <- err
	}()
	go func() {
		m, err := s.resolveModel(bg, "x/m")
		assert.NoError(t, err)
		got <- pair{m.BaseURL, m.APIKey}
	}()
	time.Sleep(200 * time.Millisecond) // the readers race the paused write
	close(release)
	require.NoError(t, <-updated)
	require.NoError(t, <-fetched)
	assert.Contains(t, []pair{{a.URL, "key-A-123456"}, {b.URL, "key-B-654321"}}, <-got)
	for _, h := range a.Headers() {
		assert.NotContains(t, h.Get("Authorization"), "key-B", "service A got B's key")
	}
	for _, h := range b.Headers() {
		assert.NotContains(t, h.Get("Authorization"), "key-A", "service B got A's key")
	}
}

// Final review #2: a model snapshot taken before its service changed or went
// away is rejected without a new Genkit instance or a request.
func TestStaleModelSnapshotRejected(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	srv := testllm.Start(t, "openai")
	ms, err := s.AddModelService(bg, ModelServiceInput{Name: "x", Kind: "openai", BaseURL: srv.URL, APIKey: "key-1234567", Models: []string{"m"}})
	require.NoError(t, err)
	runWith := func(m ai.ResolvedModel) *ai.Error {
		e, err := s.aiEngine()
		require.NoError(t, err)
		events, wait := e.Run(bg, ai.Request{Model: m, Prompt: "hi", MaxTurns: 1})
		for range events {
		}
		return wait().Err
	}

	old, err := s.resolveModel(bg, "x/m")
	require.NoError(t, err)
	_, err = s.UpdateModelService(bg, ms.ID, ModelServiceInput{Name: "x", Kind: "openai", BaseURL: srv.URL, Models: []string{"m"}})
	require.NoError(t, err)
	rerr := runWith(old)
	require.NotNil(t, rerr, "an updated service's old snapshot")
	assert.Equal(t, ai.CodeStale, rerr.Code)

	cur, err := s.resolveModel(bg, "x/m")
	require.NoError(t, err)
	assert.Nil(t, runWith(cur), "the current snapshot runs")
	require.Len(t, srv.Requests(), 1)

	require.NoError(t, s.RemoveModelService(bg, ms.ID))
	rerr = runWith(cur)
	require.NotNil(t, rerr, "a removed service's snapshot")
	assert.Equal(t, ai.CodeStale, rerr.Code)
	assert.Len(t, srv.Requests(), 1, "no request after removal")
}

// Final whole-branch review #1: a crash anywhere in an update that replaces
// or clears the key never pairs the old key with the new address after a
// restart, and the restart deletes every key entry but the current one.
func TestKeyBindingSurvivesCrash(t *testing.T) {
	crash := func(op string, after bool) func() {
		return func() {
			if op == "set" {
				keyringSet = func(svc, user, pw string) error {
					if after {
						keyring.Set(svc, user, pw)
					}
					panic("crash")
				}
			} else {
				keyringDelete = func(svc, user string) error { panic("crash") }
			}
		}
	}
	for name, c := range map[string]struct {
		action string
		crash  func()
	}{
		"replace before the key is written": {KeyReplace, crash("set", false)},
		"replace after the key is written":  {KeyReplace, crash("set", true)},
		"replace before the old key goes":   {KeyReplace, crash("delete", false)},
		"clear before the old key goes":     {KeyClear, crash("delete", false)},
	} {
		t.Run(name, func(t *testing.T) {
			keyring.MockInit()
			dir, bg := t.TempDir(), context.Background()
			s, err := New(bg, Options{DataDir: dir})
			require.NoError(t, err)
			ms, err := s.AddModelService(bg, ModelServiceInput{Name: "x", Kind: "openai", BaseURL: "https://a.example", APIKey: "key-A-123456", Models: []string{"m"}})
			require.NoError(t, err)

			get, set, del := keyringGet, keyringSet, keyringDelete
			c.crash()
			func() {
				defer func() { recover() }()
				s.UpdateModelService(bg, ms.ID, ModelServiceInput{Name: "x", Kind: "openai", BaseURL: "https://b.example", APIKey: "key-B-654321", KeyAction: c.action, Models: []string{"m"}})
			}()
			keyringGet, keyringSet, keyringDelete = get, set, del
			s.Close()

			s, err = New(bg, Options{DataDir: dir}) // the restart
			require.NoError(t, err)
			t.Cleanup(func() { s.Close() })
			m, err := s.resolveModel(bg, "x/m")
			require.NoError(t, err)
			newKey := map[string]string{KeyReplace: "key-B-654321", KeyClear: ""}[c.action]
			assert.Contains(t, [][2]string{{"https://a.example", "key-A-123456"}, {"https://b.example", newKey}}, [2]string{m.BaseURL, m.APIKey})
			user := s.installID + "/model:" + itoa(ms.ID)
			for _, u := range []string{user, user + ":v2"} {
				if k, err := keyring.Get(keyringService, u); err == nil {
					assert.Equal(t, m.APIKey, k, "only the current key is left: %s", u)
				}
			}
		})
	}
}

// Final whole-branch review #1: a service from before key versions keeps its
// key (the unversioned entry) and can keep it across an update.
func TestLegacyKeyEntryKept(t *testing.T) {
	s, bg := modelSvc(t), context.Background()
	legacyService(t, s, 1, "old", "m")
	require.NoError(t, s.backfillSlugs(bg))
	require.NoError(t, keyring.Set(keyringService, s.installID+"/model:1", "legacy-key-1"))
	m, err := s.resolveModel(bg, "old/m")
	require.NoError(t, err)
	assert.Equal(t, "legacy-key-1", m.APIKey)
	_, err = s.UpdateModelService(bg, 1, ModelServiceInput{Name: "old", Kind: "openai", BaseURL: "https://a.com", Models: []string{"m", "n"}})
	require.NoError(t, err)
	m, err = s.resolveModel(bg, "old/n")
	require.NoError(t, err)
	assert.Equal(t, "legacy-key-1", m.APIKey)
}

// A removed service's key entry the keychain failed to delete goes at the
// next start.
func TestRemovedKeySwept(t *testing.T) {
	keyring.MockInit()
	dir, bg := t.TempDir(), context.Background()
	s, err := New(bg, Options{DataDir: dir})
	require.NoError(t, err)
	ms, err := s.AddModelService(bg, ModelServiceInput{Name: "x", Kind: "openai", BaseURL: "https://a.example", APIKey: "key-A-123456", Models: []string{"m"}})
	require.NoError(t, err)
	del := keyringDelete
	keyringDelete = func(svc, user string) error { return errors.New("locked") }
	require.NoError(t, s.RemoveModelService(bg, ms.ID))
	keyringDelete = del
	user := s.modelKeyUser(ms.ID, 1)
	_, err = keyring.Get(keyringService, user)
	require.NoError(t, err, "left behind")
	s.Close()
	s, err = New(bg, Options{DataDir: dir})
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	_, err = keyring.Get(keyringService, user)
	assert.ErrorIs(t, err, keyring.ErrNotFound)
}
