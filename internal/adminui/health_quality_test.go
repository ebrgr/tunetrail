package adminui_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/adminui"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

// TestHealthQuality097 renders the history quality section on the health page with the
// production templates: counts are profile-scoped, the page works without JavaScript, and both
// languages render the same conservative explanations (ISSUE-097).
func TestHealthQuality097(t *testing.T) {
	ctx := context.Background()
	s, err := sqlite.NewInMemory()
	require.NoError(t, err)
	defer s.Close(ctx)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "admin", Password: "original-password", Role: models.UserRoleAdmin})
	require.NoError(t, err)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "maria", Password: "original-password", Role: models.UserRoleUser})
	require.NoError(t, err)
	_, err = s.SaveUser(ctx, db.SaveUserOpts{Username: "joao", Password: "original-password", Role: models.UserRoleUser})
	require.NoError(t, err)

	now := time.Now().Unix()
	// Profile 1: catalog track 901 (with duration), standalone occurrence 902 (no catalog row).
	require.NoError(t, s.Exec(`INSERT INTO releases(id) VALUES(901);
		INSERT INTO tracks(id,release_id,duration) VALUES(901,901,180);
		INSERT INTO recordings(id) VALUES(902);
		INSERT INTO occurrences(id,recording_id,presented_title) VALUES(902,902,'Fictional Loose');
		INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin,duration_played) VALUES
			(1,901,1700000000,'quality-anchor','listenbrainz_api',NULL),
			(1,901,1700000100,'quality-second','listenbrainz_api',120),
			(1,902,1700000200,'quality-standalone','listenbrainz_api',NULL),
			(1,901,1700000300,'gap-start','listenbrainz_api',NULL),
			(1,901,1700000300+10*86400,'gap-middle','listenbrainz_api',NULL),
			(1,901,1700000300+30*86400,'gap-end','listenbrainz_api',NULL);
		INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('quality-engine',1,'listenbrainz',0);
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version)
			VALUES('quality-estimated',1,'quality-engine',1,'listenbrainz','1','quality',0,'single',?1,NULL,'estimated','start',
				json_object('client','est-client'),'fixture','1'),
			      ('quality-future',1,'quality-engine',1,'listenbrainz','1','quality',1,'single',?2,?2+2*86400,'second','start',
				json_object('client','future-client'),'fixture','1'),
			      ('quality-stale',1,'quality-engine',1,'listenbrainz','1','quality',2,'single',?3,1700000000,'second','start',
				json_object('client','quiet-client'),'fixture','1'),
			      ('quality-active',1,'quality-engine',1,'listenbrainz','1','quality',3,'single',?4,1700000100,'second','start',
				json_object('client','active-client'),'fixture','1');
		INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,
			item_ordinal,operation,received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,
			state,identity_status,duplicate_decision,stored_reason_codes,stored_rule_version,stored_evidence,resolved_at,event_id,occurrence_id,recording_id)
			SELECT 'quality-duplicate',l.profile_id,'quality-engine',1,'listenbrainz','1','quality',4,'single',?5,1700000000,'second','start',
				json_object('client','dup-client'),'fixture','1','duplicate','resolved','same',json_array('same_source_event'),
				'duplicate-v1','{}',?5+1,l.event_id,l.track_id,o.recording_id
			FROM listens l JOIN occurrences o ON o.id=l.track_id WHERE l.profile_id=1 AND l.event_id='quality-anchor';`,
		now-100, now-100, now-10*86400, now, now-50))
	// Profile 2: one measured listen, so the owner sees different numbers.
	require.NoError(t, s.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin,duration_played)
		VALUES(2,901,1700000000,'second-quality','listenbrainz_api',90)`))

	catalog, err := i18n.Load("../../langs")
	require.NoError(t, err)
	h, err := adminui.New(s, adminui.Options{ImageCache: imagecache.New(t.TempDir()), Languages: catalog, DisableRateLimit: true})
	require.NoError(t, err)
	call := func(method, path string, v url.Values, cookie *http.Cookie, language string) *httptest.ResponseRecorder {
		t.Helper()
		var body io.Reader
		if v != nil {
			body = strings.NewReader(v.Encode())
		}
		req := httptest.NewRequest(method, path, body)
		if v != nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if language != "" {
			req.AddCookie(&http.Cookie{Name: "tunetrail_language", Value: language})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	csrfField := regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
	signIn := func(name string) *http.Cookie {
		form := call("GET", "/login", nil, nil, "")
		token := csrfField.FindStringSubmatch(form.Body.String())
		require.Len(t, token, 2)
		logged := call("POST", "/admin/login", url.Values{"csrf_token": {token[1]}, "username": {name}, "password": {"original-password"}}, form.Result().Cookies()[0], "")
		require.Equal(t, 303, logged.Code)
		for _, c := range logged.Result().Cookies() {
			if c.MaxAge >= 0 && c.Value != "" {
				return c
			}
		}
		t.Fatal("no session")
		return nil
	}
	admin, maria := signIn("admin"), signIn("maria")

	rootPage := call("GET", "/admin/health?profile=1", nil, admin, "")
	require.Equal(t, http.StatusOK, rootPage.Code, rootPage.Body.String())
	body := rootPage.Body.String()
	require.Contains(t, body, "History quality")
	require.Contains(t, body, "5 listens have no measured play time; the track length is used as an estimate.")
	require.Contains(t, body, "Of these, 1 has no duration at all and counts as zero in time totals.")
	require.Contains(t, body, "1 listen arrived without a time from the source; the moment it arrived was used.")
	require.Contains(t, body, "1 listen claims a time more than one day after it arrived — possibly a clock ahead or a wrong date.")
	require.Contains(t, body, "1 submission repeated a listen that already existed (same track and time) and was not counted again.")
	require.Contains(t, body, "1 source has sent nothing for 7 days or more — this can just mean no music was played.")
	require.Contains(t, body, "The longest stretch with no listens is 20 days — long breaks are usually just time away from music, not a fault.")
	require.Contains(t, body, "quiet-client")

	ownerPage := call("GET", "/admin/health?profile=2", nil, maria, "")
	require.Equal(t, http.StatusOK, ownerPage.Code)
	require.Contains(t, ownerPage.Body.String(), "History quality")
	require.Contains(t, ownerPage.Body.String(), "All listens have a measured play time.")
	require.NotContains(t, ownerPage.Body.String(), "The longest stretch with no listens is 20 days", "profile 1 numbers stay out")
	require.NotContains(t, ownerPage.Body.String(), "quiet-client", "profile 1 sources stay out")

	// The empty profile renders the zero states without any data from the other profiles.
	emptyAdmin := call("GET", "/admin/health?profile=3", nil, admin, "")
	require.Equal(t, http.StatusOK, emptyAdmin.Code)
	require.Contains(t, emptyAdmin.Body.String(), "All listens have a measured play time.")
	require.Contains(t, emptyAdmin.Body.String(), "No repeated submissions.")
	require.Contains(t, emptyAdmin.Body.String(), "No stretch without listens longer than a week.")

	// The same section renders in Portuguese with the same conservative structure.
	ptPage := call("GET", "/admin/health?profile=1", nil, admin, "pt-BR")
	require.Equal(t, http.StatusOK, ptPage.Code)
	require.Contains(t, ptPage.Body.String(), "Qualidade do histórico")
	require.Contains(t, ptPage.Body.String(), "5 escutas não têm tempo de reprodução medido; a duração da faixa é usada como estimativa.")
	require.Contains(t, ptPage.Body.String(), "Desta, 1 não tem duração alguma e conta como zero nos totais de tempo.")
	require.Contains(t, ptPage.Body.String(), "1 escuta chegou sem horário da fonte; foi usado o momento em que chegou.")
	require.Contains(t, ptPage.Body.String(), "1 escuta informa um horário mais de um dia depois de ter chegado — pode ser relógio adiantado ou data errada.")
	require.Contains(t, ptPage.Body.String(), "1 envio repetiu uma escuta que já existia (mesma faixa e horário) e não foi contado de novo.")
	require.Contains(t, ptPage.Body.String(), "1 fonte não envia nada há 7 dias ou mais — pode ser apenas um período sem ouvir.")
	require.Contains(t, ptPage.Body.String(), "A maior lacuna sem escutas é de 20 dias — pausas longas costumam ser só um período sem ouvir, não uma falha.")
}
