package projects

// idleSQL is true for project row p when no gateway tab is connecting,
// connected or reconnecting and its last activity is older than the cutoff
// bound to the cutoff parameter. Every restart path that waits for idle uses it.
//
// gateway_tabs.project_id holds the project name. last_activity is a
// TIMESTAMP without time zone; both sides are cast to timestamptz so the
// cutoff compares instants instead of the gateway's local wall clock.
func idleSQL(cutoff string) string {
	return `(p.last_activity IS NULL OR p.last_activity::timestamptz < ` + cutoff + `::timestamptz)
  AND NOT EXISTS (
    SELECT 1 FROM gateway_tabs t
    WHERE t.project_id = p.name
      AND t.status IN ('connecting', 'connected', 'reconnecting')
  )`
}
