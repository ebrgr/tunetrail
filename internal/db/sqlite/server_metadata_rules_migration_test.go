package sqlite

import (
	"testing"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/stretchr/testify/require"
)

// TestServerMetadataRulesMigration upgrades a version 3 database with rules in two profiles (ISSUE-270,
// decision-023). Identical definitions merge into one, an administrator's copy goes first and keeps its
// id and revision, only rules an administrator had on stay on, and nothing is dropped.
func TestServerMetadataRulesMigration(t *testing.T) {
	s, _, _ := migrationDB(t, consolidatedVersion)
	execSQL(t, s, `INSERT INTO users(id,username,role,password) VALUES(1,'admin','admin',X'01'),(2,'member','user',X'01')`)
	execSQL(t, s, `INSERT INTO listening_profiles(id,user_id,slug,display_name,created_at) VALUES(1,1,'owner','Owner',0),(2,2,'member','Member',0)`)
	// The member's rules are created first, so ids alone would put them ahead of the administrator's.
	execSQL(t, s, `INSERT INTO metadata_rules(id,profile_id,position,field,operation,pattern,replacement,client,active,revision) VALUES
		(1,2,1,'title','suffix',' [Official Video]','','',1,1),
		(2,2,2,'title','replace','Song','Member','',1,1),
		(3,2,3,'release','suffix',' (Deluxe)','','',0,4),
		(4,1,1,'title','suffix',' [Official Video]','','',1,3),
		(5,1,2,'title','replace','Song','Admin','',0,2),
		(9,1,3,'artist','suffix',' - Topic','','',0,1)`)
	// Rule 9 was deleted after a listen recorded it; its id must never return.
	execSQL(t, s, `DELETE FROM metadata_rules WHERE id=9`)
	upgradeToCurrent(t, s)

	rows := column(t, s, `SELECT id||':'||position||':'||field||':'||pattern||':'||replacement||':'||active||':'||revision
		FROM server_metadata_rules ORDER BY position`)
	require.Equal(t, []string{
		"4:1:title: [Official Video]::1:3", // merged copy: the administrator's id, revision and state
		"5:2:title:Song:Admin:0:2",         // conflicting replacement: the administrator's goes first
		"2:3:title:Song:Member:0:1",        // a member's rule arrives off
		"3:4:release: (Deluxe)::0:4",
	}, rows)
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM sqlite_schema WHERE name IN ('metadata_rules','idx_metadata_rules_order')`))

	// New rules continue after the preserved ids and positions.
	saved, err := s.SaveMetadataRule(t.Context(), videoSuffix)
	require.NoError(t, err)
	require.Greater(t, saved.ID, int64(9))
	require.Equal(t, 5, scalar(t, s, `SELECT position FROM server_metadata_rules WHERE id=?`, saved.ID))

	// A database whose old table never held a rule starts the counter with the first one.
	empty, _, _ := migrationDB(t, consolidatedVersion)
	upgradeToCurrent(t, empty)
	first, err := empty.SaveMetadataRule(t.Context(), videoSuffix)
	require.NoError(t, err)
	require.Equal(t, int64(1), first.ID)
}

// TestRegexMetadataRulesMigration upgrades a database with rules through migration 005 (ISSUE-137,
// decision-024): the literal rules keep their ids and revisions, deleted ids stay retired, and a regex rule
// with an empty replacement can be saved afterwards.
func TestRegexMetadataRulesMigration(t *testing.T) {
	s, _, _ := migrationDB(t, consolidatedVersion)
	execSQL(t, s, `INSERT INTO users(id,username,role,password) VALUES(1,'admin','admin',X'01')`)
	execSQL(t, s, `INSERT INTO listening_profiles(id,user_id,slug,display_name,created_at) VALUES(1,1,'owner','Owner',0)`)
	execSQL(t, s, `INSERT INTO metadata_rules(id,profile_id,position,field,operation,pattern,replacement,client,active,revision) VALUES
		(3,1,1,'title','suffix',' [Official Video]','','',1,2),
		(7,1,2,'release','replace','A','B','',0,1)`)
	execSQL(t, s, `DELETE FROM metadata_rules WHERE id=7`)
	upgradeToCurrent(t, s)

	require.Equal(t, []string{"3:1:suffix:1:2"}, column(t, s,
		`SELECT id||':'||position||':'||operation||':'||active||':'||revision FROM server_metadata_rules`))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM sqlite_schema WHERE name='idx_server_metadata_rules_order'`))

	saved, err := s.SaveMetadataRule(t.Context(), ingest.Rule{Field: ingest.FieldRelease, Operation: ingest.Regex,
		Pattern: `(?i)\s*\((remaster|deluxe)[^)]*\)$`})
	require.NoError(t, err)
	require.Greater(t, saved.ID, int64(7))
}
