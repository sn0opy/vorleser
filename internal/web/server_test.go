package web

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vorleser/internal/jobs"
	"vorleser/internal/tts"
)

type response struct {
	status int
	header http.Header
	body   []byte
}

func request(t *testing.T, method, url, body string, header map[string]string) response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("u", "p")
	for k, v := range header {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{status: resp.StatusCode, header: resp.Header, body: raw}
}

func newServer(t *testing.T, m *jobs.Manager, languages ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(New(m, tts.NewCatalog(nil), Options{User: "u", Password: "p", Languages: languages}).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func post(t *testing.T, method, u string, form url.Values) response {
	t.Helper()
	return request(t, method, u, form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded", "HX-Request": "true"})
}

func finished(t *testing.T, m *jobs.Manager, title string, duration float64) jobs.Job {
	t.Helper()
	j, err := m.Submit("https://example.org/"+url.PathEscape(title), jobs.Wish{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	j, err = m.Update(j.ID, func(j *jobs.Job) { j.Status, j.Title, j.Duration, j.Lang = jobs.Done, title, duration, "en" })
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func openManager(t *testing.T) *jobs.Manager {
	t.Helper()
	m, err := jobs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func update(t *testing.T, m *jobs.Manager, id string, fn func(*jobs.Job)) {
	t.Helper()
	if _, err := m.Update(id, fn); err != nil {
		t.Error(err)
	}
}

func TestLiveStreamFollowsGrowingFile(t *testing.T) {
	m := openManager(t)
	j, err := m.Submit("https://example.org/a", jobs.Wish{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	update(t, m, j.ID, func(j *jobs.Job) { j.Status = jobs.Speaking })
	srv := newServer(t, m, "de")

	var chunks [][]byte
	var want bytes.Buffer
	for i := range 5 {
		chunks = append(chunks, bytes.Repeat([]byte{byte('a' + i)}, 10_000))
		want.Write(chunks[i])
	}
	writerDone := make(chan struct{})
	defer func() { <-writerDone }() // the last job.json save may outlive the stream
	go func() {
		defer close(writerDone)
		f, err := os.Create(m.AudioPath(j.ID))
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		for i, chunk := range chunks {
			if _, err := f.Write(chunk); err != nil {
				t.Error(err)
			}
			update(t, m, j.ID, func(j *jobs.Job) { j.SegmentsDone = i + 1 })
			time.Sleep(50 * time.Millisecond)
		}
		update(t, m, j.ID, func(j *jobs.Job) { j.Status = jobs.Done })
	}()

	resp := request(t, http.MethodGet, srv.URL+"/audio/"+j.ID+".mp3", "", nil)
	if resp.status != http.StatusOK || !bytes.Equal(resp.body, want.Bytes()) {
		t.Fatalf("status %d, got %d bytes, want %d", resp.status, len(resp.body), want.Len())
	}
}

func TestAuthRequired(t *testing.T) {
	srv := newServer(t, openManager(t))

	noAuth := map[string]string{"Authorization": ""}
	for path, want := range map[string]int{
		"/":                 http.StatusUnauthorized,
		"/events":           http.StatusUnauthorized,
		"/static/player.js": http.StatusUnauthorized,
		"/audio/x.mp3":      http.StatusUnauthorized,
		"/healthz":          http.StatusOK,
	} {
		if resp := request(t, http.MethodGet, srv.URL+path, "", noAuth); resp.status != want {
			t.Errorf("%s: status %d, want %d", path, resp.status, want)
		}
	}
	resp := request(t, http.MethodGet, srv.URL+"/", "", map[string]string{"Authorization": "Basic dTp3cm9uZw=="})
	if resp.status != http.StatusUnauthorized || !strings.Contains(resp.header.Get("WWW-Authenticate"), "Basic") {
		t.Errorf("wrong password: status %d, WWW-Authenticate %q", resp.status, resp.header.Get("WWW-Authenticate"))
	}
}

func TestPageAndFinishedAudio(t *testing.T) {
	m := openManager(t)
	j := finished(t, m, "Grüße: aus/Köln", 10)
	if err := os.WriteFile(m.AudioPath(j.ID), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	tg, _ := m.Submit("https://example.org/tg", jobs.Wish{}, &jobs.TelegramRef{ChatID: 424242, ReplyTo: 7})
	update(t, m, tg.ID, func(j *jobs.Job) { j.Title = "<script>alert(1)</script>" })
	srv := newServer(t, m)

	page := request(t, http.MethodGet, srv.URL+"/", "", nil)
	for _, want := range []string{"<html", "htmx.org@4.0.2", `id="row-` + j.ID + `"`, "Grüße: aus/Köln", "&lt;script&gt;"} {
		if !bytes.Contains(page.body, []byte(want)) {
			t.Errorf("page lacks %q", want)
		}
	}
	if bytes.Contains(page.body, []byte("424242")) || bytes.Contains(page.body, []byte("<script>alert")) {
		t.Error("page leaks the Telegram chat id or unescaped titles")
	}

	resp := request(t, http.MethodGet, srv.URL+"/audio/"+j.ID+".mp3?download=1", "", map[string]string{"Range": "bytes=2-4"})
	if resp.status != http.StatusPartialContent || string(resp.body) != "234" {
		t.Fatalf("range: status %d, body %q", resp.status, resp.body)
	}
	if cd := resp.header.Get("Content-Disposition"); cd != `attachment; filename*=utf-8''Gr%C3%BC%C3%9Fe%20ausK%C3%B6ln.mp3` {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if ct := resp.header.Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("Content-Type = %q", ct)
	}
	if resp := request(t, http.MethodGet, srv.URL+"/audio/"+j.ID+".wav", "", nil); resp.status != http.StatusNotFound {
		t.Errorf("wrong extension: status %d", resp.status)
	}
	if resp := request(t, http.MethodGet, srv.URL+"/static/player.js", "", nil); resp.status != http.StatusOK {
		t.Errorf("player.js: status %d", resp.status)
	}
}

func TestCover(t *testing.T) {
	m := openManager(t)
	j := finished(t, m, "A", 10)
	srv := newServer(t, m)
	cover := srv.URL + "/jobs/" + j.ID + "/cover"

	if resp := request(t, http.MethodGet, cover, "", nil); resp.status != http.StatusNotFound {
		t.Errorf("without cover: status %d", resp.status)
	}
	if err := os.WriteFile(m.CoverPath(j.ID), []byte("\xff\xd8jpeg"), 0o600); err != nil {
		t.Fatal(err)
	}
	update(t, m, j.ID, func(j *jobs.Job) { j.HasCover = true })

	if body := request(t, http.MethodGet, srv.URL+"/", "", nil).body; !bytes.Contains(body, []byte(`src="/jobs/`+j.ID+`/cover"`)) {
		t.Errorf("list lacks the cover: %s", body)
	}
	if resp := request(t, http.MethodGet, cover, "", nil); resp.status != http.StatusOK || string(resp.body) != "\xff\xd8jpeg" {
		t.Errorf("cover: status %d, body %q", resp.status, resp.body)
	}
}

func TestCreate(t *testing.T) {
	m := openManager(t)
	srv := newServer(t, m, "de")

	for _, form := range []url.Values{
		{"url": {"ftp://example.org"}},
		{"url": {"https://example.org"}, "lang": {"xx"}},
		{"url": {"https://example.org"}, "voice": {"xx:Nele"}},
	} {
		resp := post(t, http.MethodPost, srv.URL+"/jobs", form)
		if resp.status != http.StatusUnprocessableEntity || resp.header.Get("HX-Retarget") != "#error" {
			t.Errorf("%v: status %d, retarget %q", form, resp.status, resp.header.Get("HX-Retarget"))
		}
	}

	resp := post(t, http.MethodPost, srv.URL+"/jobs", url.Values{"url": {" https://example.org/a "}, "lang": {"DE"}, "voice": {"de:Nele"}})
	if resp.status != http.StatusOK || !bytes.Contains(resp.body, []byte(`<p id="error" role="alert" hx-swap-oob="true"></p>`)) {
		t.Fatalf("create: status %d, body %s", resp.status, resp.body)
	}
	all := m.List()
	if len(all) != 1 || all[0].URL != "https://example.org/a" || all[0].LangWish != "de" || all[0].VoiceWish["de"] != "Nele" {
		t.Errorf("jobs = %+v", all)
	}
}

func TestRegenerate(t *testing.T) {
	m := openManager(t)
	j, _ := m.Submit("https://example.org/a", jobs.Wish{}, nil)
	srv := newServer(t, m, "de", "en")
	path := srv.URL + "/jobs/" + j.ID + "/regenerate"

	if resp := request(t, http.MethodGet, path, "", nil); resp.status != http.StatusNotFound {
		t.Errorf("dialog for unfinished job: status %d", resp.status)
	}
	if resp := post(t, http.MethodPost, path, url.Values{"lang": {"en"}}); resp.header.Get("HX-Retarget") != "#regen-error" {
		t.Errorf("unfinished: status %d, retarget %q", resp.status, resp.header.Get("HX-Retarget"))
	}
	update(t, m, j.ID, func(j *jobs.Job) { j.Status, j.Lang, j.Voice = jobs.Done, "de", "Nele" })
	if resp := request(t, http.MethodGet, path, "", nil); resp.status != http.StatusOK || !bytes.Contains(resp.body, []byte(`<option value="de" selected>`)) {
		t.Errorf("dialog: status %d, body %s", resp.status, resp.body)
	}
	if resp := post(t, http.MethodPost, path, url.Values{"lang": {"xx"}}); resp.status != http.StatusUnprocessableEntity {
		t.Errorf("bad language: status %d", resp.status)
	}
	if resp := post(t, http.MethodPost, path, url.Values{"lang": {"en"}, "voice": {"en:Emma"}}); resp.status != http.StatusOK {
		t.Errorf("regenerate: status %d", resp.status)
	}
	var fresh jobs.Job
	for _, x := range m.List() {
		if x.Replaces == j.ID {
			fresh = x
		}
	}
	if fresh.LangWish != "en" || fresh.VoiceWish["en"] != "Emma" {
		t.Errorf("new job = %+v", fresh)
	}
}

func TestPlayPositionAndDelete(t *testing.T) {
	m := openManager(t)
	j := finished(t, m, "A", 100)
	srv := newServer(t, m)

	resp := post(t, http.MethodPost, srv.URL+"/play/"+j.ID, url.Values{"pos": {"12"}})
	if resp.status != http.StatusOK || !bytes.Contains(resp.body, []byte(`data-id="`+j.ID+`"`)) || !bytes.Contains(resp.body, []byte(`data-pos="12"`)) {
		t.Fatalf("play: status %d, body %s", resp.status, resp.body)
	}
	if resp := post(t, http.MethodPost, srv.URL+"/position/"+j.ID, url.Values{"pos": {"30"}}); resp.status != http.StatusNoContent {
		t.Errorf("position: status %d", resp.status)
	}
	page := request(t, http.MethodGet, srv.URL+"/", "", nil).body
	if !bytes.Contains(page, []byte(`data-pos="30"`)) || !bytes.Contains(page, []byte(`width:30.0%`)) {
		t.Errorf("page does not resume at 30 s: %s", page)
	}

	if resp := post(t, http.MethodDelete, srv.URL+"/jobs/"+j.ID, nil); resp.status != http.StatusOK {
		t.Errorf("delete: status %d", resp.status)
	}
	if page := request(t, http.MethodGet, srv.URL+"/", "", nil).body; !bytes.Contains(page, []byte(`<section id="hero" hidden>`)) {
		t.Errorf("player not empty after deleting the current job: %s", page)
	}
}

func TestUpNext(t *testing.T) {
	m := openManager(t)
	a, b := finished(t, m, "A", 10), finished(t, m, "B", 10)
	waiting, _ := m.Submit("https://example.org/waiting", jobs.Wish{}, nil)
	srv := newServer(t, m)

	post(t, http.MethodPost, srv.URL+"/play/"+a.ID, nil)
	post(t, http.MethodPost, srv.URL+"/upnext/"+waiting.ID, nil)
	post(t, http.MethodPost, srv.URL+"/upnext/"+b.ID, nil)
	if page := request(t, http.MethodGet, srv.URL+"/", "", nil).body; !bytes.Contains(page, []byte("up next #2")) || !bytes.Contains(page, []byte("Up next: <b>https://example.org/waiting")) {
		t.Errorf("page after adding: %s", page)
	}

	resp := post(t, http.MethodPost, srv.URL+"/next", nil)
	if !bytes.Contains(resp.body, []byte(`data-id="`+b.ID+`"`)) || !bytes.Contains(resp.body, []byte(`data-autoplay="true"`)) {
		t.Errorf("next: %s", resp.body)
	}
	if resp := post(t, http.MethodPost, srv.URL+"/next", nil); resp.status != http.StatusNoContent {
		t.Errorf("nothing playable left: status %d", resp.status)
	}
	post(t, http.MethodDelete, srv.URL+"/upnext/"+waiting.ID, nil)
	if page := request(t, http.MethodGet, srv.URL+"/", "", nil).body; bytes.Contains(page, []byte(`class="upnext"`)) {
		t.Errorf("still queued after removing: %s", page)
	}
}

func TestStateFollowsReplacementAndPersists(t *testing.T) {
	m := openManager(t)
	old := finished(t, m, "A", 100)
	path := filepath.Join(t.TempDir(), "player.json")
	srv := New(m, tts.NewCatalog(nil), Options{StatePath: path})
	srv.state.update(func(st *playerState) {
		st.setCurrent(old.ID)
		st.Positions[old.ID] = 50
	})

	fresh, err := m.Regenerate(old.ID, jobs.Wish{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		m.Run(ctx, func(_ context.Context, id string) error {
			if id != fresh.ID {
				return nil
			}
			_, err := m.Update(id, func(j *jobs.Job) { j.Status, j.Duration = jobs.Done, 200 })
			return err
		})
	}()
	t.Cleanup(func() { cancel(); <-stopped })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, ok := m.Get(old.ID); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("old job not replaced")
		}
	}

	reloaded := loadState(path)
	if reloaded.Current != fresh.ID || reloaded.Positions[fresh.ID] != 100 {
		t.Errorf("state after replacement = %+v", reloaded.playerData)
	}
	if _, ok := reloaded.Positions[old.ID]; ok {
		t.Error("old position kept")
	}
}

func TestEventsPushListOnChange(t *testing.T) {
	m := openManager(t)
	ui := New(m, tts.NewCatalog(nil), Options{})
	srv := httptest.NewServer(ui.Handler())
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // closed by the defer below; read in a goroutine
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}

	messages := make(chan string)
	go func() {
		defer close(messages)
		var msg strings.Builder
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if line == "" && msg.Len() > 0 {
				messages <- msg.String()
				msg.Reset()
			} else if data, ok := strings.CutPrefix(line, "data: "); ok {
				msg.WriteString(data)
				msg.WriteByte('\n')
			}
		}
		_ = sc.Err()
	}()
	next := func() string {
		t.Helper()
		select {
		case msg := <-messages:
			return msg
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
			return ""
		}
	}

	if first := next(); !strings.Contains(first, `<ul id="list">`) || !strings.Contains(first, "Nothing here yet") {
		t.Fatalf("first message: %s", first)
	}
	if _, err := m.Submit("https://example.org/pushed", jobs.Wish{}, &jobs.TelegramRef{ChatID: 1}); err != nil {
		t.Fatal(err)
	}
	if msg := next(); !strings.Contains(msg, "example.org/pushed") || !strings.Contains(msg, `id="next" type="button" hx-swap-oob="true"`) {
		t.Errorf("after submit: %s", msg)
	}

	ui.Shutdown()
	select {
	case _, open := <-messages:
		if open {
			t.Error("unexpected message after shutdown")
		}
	case <-time.After(5 * time.Second):
		t.Error("stream still open after shutdown")
	}
}

func TestPositionRejectsNonFiniteValues(t *testing.T) {
	m := openManager(t)
	j := finished(t, m, "A", 100)
	srv := newServer(t, m)

	for _, pos := range []string{"Inf", "NaN", "x"} {
		if resp := post(t, http.MethodPost, srv.URL+"/position/"+j.ID, url.Values{"pos": {pos}}); resp.status != http.StatusBadRequest {
			t.Errorf("pos=%s: status %d", pos, resp.status)
		}
	}
	post(t, http.MethodPost, srv.URL+"/position/"+j.ID, url.Values{"pos": {"40"}})
	post(t, http.MethodPost, srv.URL+"/position/"+j.ID, url.Values{"pos": {"-5"}})
	if page := request(t, http.MethodGet, srv.URL+"/", "", nil).body; bytes.Contains(page, []byte("width:40.0%")) {
		t.Error("negative position did not reset the saved one")
	}
}

func TestManagerDeletionsClearPlayerState(t *testing.T) {
	m := openManager(t)
	a, b := finished(t, m, "A", 10), finished(t, m, "B", 10)
	ui := New(m, tts.NewCatalog(nil), Options{})
	ui.state.update(func(st *playerState) {
		st.setCurrent(a.ID)
		st.UpNext = []string{b.ID}
		st.Positions[a.ID] = 5
	})

	for _, id := range []string{a.ID, b.ID} {
		if err := m.Delete(id); err != nil {
			t.Fatal(err)
		}
	}
	st := ui.state.snapshot()
	if st.Current != "" || len(st.UpNext) != 0 || len(st.Positions) != 0 {
		t.Errorf("state after deletions = %+v", st)
	}
}
