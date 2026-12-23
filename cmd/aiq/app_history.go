package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/orlenko/aiq/internal/state"
	"github.com/orlenko/aiq/internal/transcript"
)

type appHistoryFailure string

func (e appHistoryFailure) Error() string { return string(e) }

const (
	appHistoryFileBytes    = 512 << 20
	appHistoryMetadataTime = 2 * time.Second
)

type appHistoryOutput struct {
	Data    any
	Partial bool
	Omitted map[string]int
}
type appHistoryAskReader func(context.Context, int64, string) (state.Ask, error)
type appHistoryDeps struct {
	input   navFactoryInput
	cache   *transcript.Cache
	source  transcript.AllDiscovery
	readAsk appHistoryAskReader
	summary func(context.Context, string) (transcript.Summary, error)
}

// appHistoryRun reads local configured roots. It neither starts a daemon nor
// changes a provider/terminal; one-shot invocations need no warm process cache.
func appHistoryRun(ctx context.Context, kind string, args []string, readAsk appHistoryAskReader) (appHistoryOutput, error) {
	return appHistoryRunWithInput(ctx, navProductionInput(), kind, args, readAsk)
}
func appHistoryRunWithInput(ctx context.Context, in navFactoryInput, kind string, args []string, readAsk appHistoryAskReader) (appHistoryOutput, error) {
	roots, err := in.roots(ctx)
	if err != nil {
		return appHistoryOutput{}, appHistoryFailure("unavailable")
	}
	d := appHistoryDeps{input: in, cache: transcript.NewCacheWithFileLimit(appHistoryFileBytes), source: transcript.NewIndex(roots), readAsk: readAsk}
	return d.run(ctx, roots, kind, args)
}
func (d appHistoryDeps) run(ctx context.Context, roots transcript.Roots, kind string, args []string) (appHistoryOutput, error) {
	opts := map[string]string{}
	for len(args) > 0 {
		if len(args) < 2 || !strings.HasPrefix(args[0], "--") {
			return appHistoryOutput{}, appHistoryFailure("invalid_request")
		}
		key := args[0][2:]
		if _, duplicate := opts[key]; duplicate {
			return appHistoryOutput{}, appHistoryFailure("invalid_request")
		}
		opts[key] = args[1]
		args = args[2:]
	}
	allowed := map[string]bool{}
	switch kind {
	case "sessions":
		allowed = map[string]bool{"limit": true, "before": true, "search": true}
	case "conversation":
		allowed = map[string]bool{"provider": true, "id": true, "at": true, "anchor": true, "before": true, "after": true, "chain": true}
	case "ask-context":
		allowed = map[string]bool{"id": true, "revision": true}
	default:
		return appHistoryOutput{}, appHistoryFailure("invalid_request")
	}
	for key, value := range opts {
		if !allowed[key] || value == "" || len(value) > 512 {
			return appHistoryOutput{}, appHistoryFailure("invalid_request")
		}
	}
	if kind == "sessions" {
		return d.sessions(ctx, roots, opts)
	}
	if kind == "ask-context" {
		return d.askContext(ctx, opts)
	}
	if !transcript.IsFullID(opts["provider"], opts["id"]) || appHistoryOptionCount(opts, "at", "anchor", "before", "after") > 1 {
		return appHistoryOutput{}, appHistoryFailure("invalid_request")
	}
	if opts["chain"] != "" {
		// The whole aiq long chain, paged by message: no place in it by time or anchor.
		if opts["chain"] != "1" || appHistoryOptionCount(opts, "at", "anchor") > 0 {
			return appHistoryOutput{}, appHistoryFailure("invalid_request")
		}
		s, err := d.session(ctx, opts["provider"], opts["id"])
		if err != nil {
			return appHistoryOutput{}, err
		}
		return d.chainConversation(ctx, opts["provider"], opts["id"], s, opts["before"], opts["after"])
	}
	var at int64
	if opts["at"] != "" {
		var err error
		at, err = strconv.ParseInt(opts["at"], 10, 64)
		if err != nil || at <= 0 {
			return appHistoryOutput{}, appHistoryFailure("invalid_request")
		}
	}
	s, err := d.session(ctx, opts["provider"], opts["id"])
	if err != nil {
		return appHistoryOutput{}, err
	}
	data, partial, err := appHistoryWindowAtKey(ctx, s, at, opts["before"], opts["after"], opts["anchor"])
	return appHistoryTranscriptOutput(data, partial, s), err
}

func appHistoryTranscriptOutput(data any, partial bool, s *transcript.Session) appHistoryOutput {
	skipped := appHistorySkipped(s)
	out := appHistoryOutput{Data: data, Partial: partial, Omitted: map[string]int{}}
	if skipped > 0 {
		out.Partial = true
		out.Omitted["records"] = skipped
	}
	return out
}
func appHistoryOptionCount(opts map[string]string, keys ...string) int {
	n := 0
	for _, key := range keys {
		if opts[key] != "" {
			n++
		}
	}
	return n
}
func appHistoryText(raw string, limit int) (string, bool) {
	if len(raw) <= limit {
		return raw, false
	}
	end := limit
	for end > 0 && !utf8.RuneStart(raw[end]) {
		end--
	}
	return raw[:end], true
}
func appHistoryLabel(raw string) string {
	text := []rune(transcript.Clean(raw))
	if len(text) > 280 {
		text = text[:280]
	}
	return string(text)
}
func appHistoryMillis(at time.Time) int64 {
	if at.IsZero() {
		return 0
	}
	return at.UnixMilli()
}

type appRecentCandidate struct {
	candidate transcript.Candidate
	at        int64
	key       string
}

func appHistoryCandidateKey(c transcript.Candidate) string {
	sum := sha256.Sum256([]byte(c.Provider + "\x00" + c.Path))
	return hex.EncodeToString(sum[:16])
}
func appHistoryRecent(ctx context.Context, candidates []transcript.Candidate, limit int, before string) ([]appRecentCandidate, int, int, error) {
	var beforeAt int64
	var beforeKey string
	if before != "" {
		parts := strings.Split(before, ".")
		if len(parts) != 2 || len(parts[1]) != 32 {
			return nil, 0, 0, appHistoryFailure("invalid_request")
		}
		var err error
		beforeAt, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return nil, 0, 0, appHistoryFailure("invalid_request")
		}
		if _, err = hex.DecodeString(parts[1]); err != nil {
			return nil, 0, 0, appHistoryFailure("invalid_request")
		}
		beforeKey = parts[1]
	}
	rows := make([]appRecentCandidate, 0, len(candidates))
	unreadable := 0
	seen := map[string]bool{}
	for _, c := range candidates {
		if ctx.Err() != nil {
			return nil, 0, unreadable, appHistoryFailure("busy")
		}
		key := appHistoryCandidateKey(c)
		if seen[key] {
			continue
		}
		seen[key] = true
		snap, err := transcript.Stat(c.Path)
		if err != nil {
			unreadable++
			continue
		}
		at := snap.Mtime
		if before != "" && (at > beforeAt || at == beforeAt && key <= beforeKey) {
			continue
		}
		rows = append(rows, appRecentCandidate{c, at, key})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].at != rows[j].at {
			return rows[i].at > rows[j].at
		}
		return rows[i].key < rows[j].key
	})
	total := len(rows)
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, total, unreadable, nil
}
func (d appHistoryDeps) sessions(ctx context.Context, roots transcript.Roots, opts map[string]string) (appHistoryOutput, error) {
	limit := 100
	if opts["limit"] != "" {
		n, err := strconv.Atoi(opts["limit"])
		if err != nil || n < 1 || n > 500 {
			return appHistoryOutput{}, appHistoryFailure("invalid_request")
		}
		limit = n
	}
	// Keep free-form text out of the bridge's argument grammar.
	var query string
	if encoded := opts["search"]; encoded != "" {
		raw, err := hex.DecodeString(encoded)
		query = strings.ToLower(string(raw))
		if err != nil || !utf8.Valid(raw) || strings.TrimSpace(query) == "" || oneLine(query) != query {
			return appHistoryOutput{}, appHistoryFailure("invalid_request")
		}
	}
	search := newMessageQuery(query)
	// Amortize discovery across more files on subsequent search pages.
	// Keep the same result bound for large sets of matches.
	if query != "" && opts["before"] != "" && opts["limit"] == "" {
		limit = 500
	}
	candidates, err := d.source.AllCandidates(ctx)
	if err != nil {
		return appHistoryOutput{}, appHistoryFailure("unavailable")
	}
	selected, total, unreadable, err := appHistoryRecent(ctx, candidates, limit, opts["before"])
	if err != nil {
		return appHistoryOutput{}, err
	}
	// Discovery stats every path again on each page. Count its failures
	// once, then add only failures of individual reads on later pages.
	if query != "" && opts["before"] != "" {
		unreadable = 0
	}
	names := d.source.CodexNames(ctx)
	summaries := []transcript.Summary{}
	scanned := 0
	slow := 0
	large := 0
	cursor := ""
	byID := map[string]int{}
	var matches []appHistoryMatch
	skipped := 0
	parseCtx := ctx
	parseCancel := func() {}
	if deadline, ok := ctx.Deadline(); ok {
		parseCtx, parseCancel = context.WithDeadline(ctx, deadline.Add(-appHistoryMetadataTime))
	}
	defer parseCancel()
	parseSummary := d.summary
	if parseSummary == nil {
		parseSummary = d.cache.Summary
	}
	for _, candidate := range selected {
		if parseCtx.Err() != nil {
			break
		}
		one, cancelOne := context.WithTimeout(parseCtx, 4*time.Second)
		var row transcript.Summary
		var match appHistoryMatch
		var err error
		var omitted int
		if query == "" {
			row, err = parseSummary(one, candidate.candidate.Path)
		} else {
			row, match, omitted, err = d.searchSession(one, candidate.candidate.Path, search)
		}
		cancelOne()
		if errors.Is(err, transcript.ErrBudget) && parseCtx.Err() != nil && scanned > 0 && query != "" {
			// Retry with a full per-file budget at the start of the next page.
			break
		}
		skipped += omitted
		scanned++
		cursor = fmt.Sprintf("%d.%s", candidate.at, candidate.key)
		if errors.Is(err, transcript.ErrBudget) {
			slow++
			continue
		}
		if errors.Is(err, transcript.ErrTooLarge) {
			large++
			continue
		}
		if err != nil {
			unreadable++
			continue
		}
		if row.Empty {
			continue
		}
		if row.Provider != candidate.candidate.Provider || !transcript.IsFullID(row.Provider, row.ID) {
			unreadable++
			continue
		}
		if row.Cwd == "" {
			row.Cwd = candidate.candidate.Directory
		}
		if row.Provider == "codex" && names[row.ID] != "" {
			row.Label = names[row.ID]
		}
		key := row.Provider + "/" + row.ID
		if _, ok := byID[key]; ok {
			continue
		}
		if query != "" {
			matches = append(matches, match)
		}
		byID[key] = len(summaries)
		summaries = append(summaries, row)
		if query != "" && len(summaries) == 100 {
			break
		}
	}
	// Leave a little time for launch metadata and ask counts. A timed-out parse
	// still returns the completed recent window and a cursor to continue it.
	metaCtx, cancel := context.WithTimeout(ctx, appHistoryMetadataTime)
	defer cancel()
	policy := navProductionPolicy()
	f := &navFactory{input: d.input, policy: policy, askSlots: make(chan struct{}, 1)}
	run := &navListRun{limit: policy.sessions.rowBytes, needed: map[string]struct{}{}, cancel: cancel}
	extras, extraErr := f.listExtras(metaCtx, roots, navListQuery{all: true, workers: true}, summaries, run)
	chains, _ := d.links(metaCtx) // without links every row stands alone
	rows := []map[string]any{}
	for i, s := range summaries {
		r := map[string]any{"kind": "session", "provider": s.Provider, "id": s.ID, "cwd": s.Cwd, "name": appHistoryLabel(s.Label), "title": appHistoryLabel(s.Title), "model": s.Model, "branch": s.Branch, "started_ms": appHistoryMillis(s.Started), "updated_ms": appHistoryMillis(s.Updated), "turns": s.Turns, "tools": s.Tools, "worker": s.Worker, "workspace": "", "workspace_known": false, "pending_asks": 0, "pending_asks_known": false, "live": "unknown", "account": "", "launcher": "", "terminal": nil, "terminal_reason": "unknown"}
		if extraErr == nil {
			r["workspace"] = extras.workspaces[i].path
			r["workspace_known"] = extras.workspaces[i].known
			r["pending_asks"] = extras.asks[i].count
			r["pending_asks_known"] = extras.asks[i].known
			r["live"] = extras.activity[i].Live
			r["account"] = extras.activity[i].Account
			r["launcher"] = extras.activity[i].Launcher
			r["lease_id"] = extras.activity[i].LeaseID
		}
		if query != "" {
			r["match"] = matches[i]
		}
		if c, ok := chains.of(s.Provider, s.ID); ok {
			r["chain"] = c
		}
		rows = append(rows, r)
	}
	if extraErr == nil && query == "" {
		for _, s := range extras.rows {
			started, _ := time.Parse(time.RFC3339Nano, s.Started)
			updated, _ := time.Parse(time.RFC3339Nano, s.Updated)
			rows = append(rows, map[string]any{"kind": "workspace", "provider": s.Provider, "id": "", "cwd": s.Cwd, "name": "", "title": "", "model": "", "branch": "", "started_ms": appHistoryMillis(started), "updated_ms": appHistoryMillis(updated), "turns": 0, "tools": 0, "worker": false, "workspace": s.Workspace, "workspace_known": s.WorkspaceKnown, "pending_asks": s.PendingAsks, "pending_asks_known": s.PendingAsksKnown, "live": s.Activity.Live, "account": s.Activity.Account, "launcher": s.Activity.Launcher, "lease_id": s.Activity.LeaseID, "terminal": nil, "terminal_reason": "no_lease"})
		}
	}
	older := total - scanned
	if older == 0 {
		cursor = ""
	}
	omitted := map[string]int{"older": older, "unreadable": unreadable, "slow": slow}
	if skipped > 0 {
		omitted["records"] = skipped
	}
	if large > 0 {
		omitted["too_large"] = large
	}
	if errors.Is(extraErr, errNavAuxTooLarge) {
		omitted["metadata_limit"] = 1
	} else if errors.Is(extraErr, context.DeadlineExceeded) {
		omitted["metadata_timeout"] = 1
	} else if extraErr != nil || extras.partial {
		omitted["metadata_incomplete"] = 1
	}
	partial := skipped > 0 || older > 0 || unreadable > 0 || slow > 0 || large > 0 || extraErr != nil || extras.partial
	data := map[string]any{
		"window":   map[string]any{"limit": limit, "scanned": scanned, "of": total, "cursor": cursor},
		"activity": map[string]any{"known": extraErr == nil && extras.summary.Known, "live": extras.summary.Live},
		"rows":     rows,
	}
	if query != "" {
		data["search"] = true
	}
	return appHistoryOutput{Data: data, Partial: partial, Omitted: omitted}, nil
}

type appHistoryMatch struct {
	Excerpt string `json:"excerpt"`
	Anchor  string `json:"anchor"`
	// Exact says the whole query is in the message as one phrase, not just its words.
	Exact bool `json:"exact"`
	// Approximate says a word matched only with a typo.
	Approximate bool `json:"approximate"`
}

func appHistorySkipped(s *transcript.Session) int {
	skipped := s.Skipped
	for _, turn := range s.Turns {
		skipped += turn.Skipped
	}
	return skipped
}

// Use the reader's exact projection, including its per-message display limit,
// before paging. Every result has an anchor the conversation can open. The first message
// with the whole query as one phrase wins over an earlier one that only has its words, and
// either wins over one that has them only with a typo.
func (d appHistoryDeps) searchSession(ctx context.Context, path string, query messageQuery) (transcript.Summary, appHistoryMatch, int, error) {
	s, _, err := d.cache.Session(ctx, path)
	if ctx.Err() != nil || errors.Is(err, transcript.ErrPreparing) {
		return transcript.Summary{}, appHistoryMatch{}, 0, transcript.ErrBudget
	}
	if err != nil || s == nil {
		return transcript.Summary{Empty: true}, appHistoryMatch{}, 0, err
	}
	messages, err := appHistoryMessages(ctx, s)
	if err != nil {
		return transcript.Summary{}, appHistoryMatch{}, 0, transcript.ErrBudget
	}
	skipped := appHistorySkipped(s)
	var hit appHistoryMatch
	for _, m := range messages {
		if ctx.Err() != nil {
			if hit.Anchor != "" {
				break // out of time: what was found still counts
			}
			return transcript.Summary{}, appHistoryMatch{}, 0, transcript.ErrBudget
		}
		excerpt, exact, ok := query.match(m.Text)
		if ok && (exact || hit.Anchor == "" || hit.Approximate) {
			hit = appHistoryMatch{Excerpt: excerpt, Anchor: m.Key, Exact: exact}
		} else if !ok && hit.Anchor == "" {
			if excerpt, ok = query.matchTypos(m.Text); ok {
				hit = appHistoryMatch{Excerpt: excerpt, Anchor: m.Key, Approximate: true}
			}
		}
		if exact {
			break
		}
	}
	if hit.Anchor != "" {
		return transcript.Summarize(s), hit, skipped, nil
	}
	return transcript.Summary{Empty: true}, appHistoryMatch{}, skipped, nil
}

func (d appHistoryDeps) session(ctx context.Context, provider, id string) (*transcript.Session, error) {
	hit, err := transcript.FindByID(ctx, d.source, provider, id, d.cache.Summary)
	if err != nil {
		if errors.Is(err, transcript.ErrNoSuchSession) {
			return nil, appHistoryFailure("not_found")
		}
		return nil, appHistoryFailure("unavailable")
	}
	s, _, err := d.cache.Session(ctx, hit.Path)
	if err != nil {
		if errors.Is(err, transcript.ErrPreparing) || ctx.Err() != nil {
			return nil, appHistoryFailure("preparing")
		}
		if errors.Is(err, transcript.ErrTooLarge) {
			return nil, appHistoryFailure("too_large")
		}
		return nil, appHistoryFailure("unavailable")
	}
	if s == nil || s.Provider != provider || s.ID != id {
		return nil, appHistoryFailure("not_found")
	}
	return s, nil
}

type appHistoryMessage struct {
	Key       string `json:"key"`
	Turn      int    `json:"turn"`
	Role      string `json:"role"`
	Source    string `json:"source,omitempty"`
	At        int64  `json:"at_ms"`
	Text      string `json:"text"`
	Bytes     int    `json:"bytes"`
	FullBytes int    `json:"full_bytes"`
	Truncated bool   `json:"truncated"`
	Anchor    bool   `json:"anchor,omitempty"`
	// Session is the message's place in a chain conversation's sessions.
	Session *int `json:"session,omitempty"`
}

func appHistoryMessages(ctx context.Context, s *transcript.Session) ([]appHistoryMessage, error) {
	return appHistoryMessagesWithQuote(ctx, s, nil)
}
func appHistoryMessagesWithQuote(ctx context.Context, s *transcript.Session, quotes []string) ([]appHistoryMessage, error) {
	out := []appHistoryMessage{}
	add := func(turn int, role, text string, at time.Time) {
		if text == "" {
			return
		}
		part := len(out)
		sum := sha256.Sum256([]byte(text))
		key := fmt.Sprintf("m%d-%d-%x", turn, part, sum[:8])
		short, cut := appHistoryText(text, 256<<10)
		if cut {
			for _, quote := range quotes {
				if len(quote) < 16 || len(quote) > 256<<10 {
					continue
				}
				at := strings.Index(text, quote)
				if at < 0 {
					continue
				}
				start := max(0, at-1024)
				if at+len(quote)-start > 256<<10 {
					start = at
				}
				for start > 0 && !utf8.RuneStart(text[start]) {
					start--
				}
				short, _ = appHistoryText(text[start:], 256<<10)
				break
			}
		}
		out = append(out, appHistoryMessage{Key: key, Turn: turn, Role: role, At: appHistoryMillis(at), Text: short, Bytes: len(short), FullBytes: len(text), Truncated: cut})
	}
	for i, t := range s.Turns {
		if ctx.Err() != nil {
			return nil, appHistoryFailure("busy")
		}
		role, source := "user", ""
		switch t.Source {
		case transcript.Aiq:
			role, source = "system", "aiq"
		case transcript.Peer:
			role, source = "system", "peer"
		case transcript.Notice:
			role, source = "system", "notice"
		}
		before := len(out)
		add(i, role, t.Prompt, t.Started)
		if len(out) > before {
			out[len(out)-1].Source = source
		}
		if len(t.Items) > 0 {
			for _, item := range t.Items {
				role := "assistant"
				if item.Kind == transcript.ItemSteer {
					role = "user"
				}
				if (item.Promotes || item.Supersedes) && len(out) > 0 && out[len(out)-1].Turn == i && out[len(out)-1].Role == "assistant" {
					if item.Promotes && out[len(out)-1].Text == item.Text {
						continue
					}
					if item.Supersedes {
						out = out[:len(out)-1]
					}
				}
				add(i, role, item.Text, item.At)
			}
		} else {
			for _, text := range t.Steers {
				add(i, "user", text, t.Started)
			}
			for _, text := range t.Earlier {
				add(i, "assistant", text, t.Started)
			}
			add(i, "assistant", t.Reply, t.ReplyAt)
		}
	}
	return out, nil
}
func appHistoryWindow(ctx context.Context, s *transcript.Session, at int64, before, after string) (map[string]any, bool, error) {
	return appHistoryWindowAtKey(ctx, s, at, before, after, "")
}
func appHistoryWindowAtKey(ctx context.Context, s *transcript.Session, at int64, before, after, key string) (map[string]any, bool, error) {
	all, err := appHistoryMessages(ctx, s)
	if err != nil {
		return nil, false, err
	}
	anchor := -1
	if key != "" {
		for i, m := range all {
			if m.Key == key {
				anchor = i
				break
			}
		}
		if anchor < 0 {
			return nil, false, appHistoryFailure("conflict")
		}
		all[anchor].Anchor = true
	} else if at > 0 {
		for i, m := range all {
			if m.At == at {
				anchor = i
				break
			}
		}
		if anchor < 0 {
			for i, t := range s.Turns {
				if appHistoryMillis(t.Started) == at {
					for j, m := range all {
						if m.Turn == i {
							anchor = j
							break
						}
					}
					break
				}
			}
		}
		if anchor < 0 {
			return nil, false, appHistoryFailure("not_found")
		}
		all[anchor].Anchor = true
	}
	return appHistorySlice(s, all, anchor, before, after)
}
func appHistorySlice(s *transcript.Session, all []appHistoryMessage, anchor int, before, after string) (map[string]any, bool, error) {
	start, end := 0, len(all)
	if before != "" || after != "" {
		key := before
		if key == "" {
			key = after
		}
		index := -1
		for i, m := range all {
			if m.Key == key {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, false, appHistoryFailure("conflict")
		}
		if before != "" {
			end = index
		} else {
			start = index + 1
		}
	}
	const budget = 3 << 20
	if anchor >= 0 {
		// The requested message must survive the output limit. Add nearby
		// context around it rather than filling the budget before reaching it.
		start, end = anchor, anchor+1
		size := len(all[anchor].Text)*6 + 512
		for start > 0 && anchor-start < 4 {
			cost := len(all[start-1].Text)*6 + 512
			if size+cost > budget {
				break
			}
			size += cost
			start--
		}
		for end < len(all) && end-anchor < 16 {
			cost := len(all[end].Text)*6 + 512
			if size+cost > budget {
				break
			}
			size += cost
			end++
		}
	} else if after != "" {
		size := 0
		j := start
		for j < end && j-start < 40 {
			cost := len(all[j].Text)*6 + 512
			if j > start && size+cost > budget {
				break
			}
			size += cost
			j++
		}
		end = j
	} else {
		size := 0
		i := end
		for i > start && end-i < 40 {
			cost := len(all[i-1].Text)*6 + 512
			if i < end && size+cost > budget {
				break
			}
			size += cost
			i--
		}
		start = i
	}
	window := append([]appHistoryMessage{}, all[start:end]...)
	truncated := false
	for i := range window {
		truncated = truncated || window[i].Truncated
	}
	prev, next := "", ""
	if start > 0 && len(window) > 0 {
		prev = window[0].Key
	}
	if end < len(all) && len(window) > 0 {
		next = window[len(window)-1].Key
	}
	data := map[string]any{"provider": s.Provider, "conversation_id": s.ID, "name": appHistoryLabel(s.Label()), "cwd": s.Cwd, "messages": window, "cursor": map[string]string{"before": prev, "after": next}}
	return data, truncated || start > 0 || end < len(all), nil
}
func (d appHistoryDeps) askContext(ctx context.Context, opts map[string]string) (appHistoryOutput, error) {
	id, err := strconv.ParseInt(opts["id"], 10, 64)
	if err != nil || id <= 0 || len(opts["revision"]) != 64 || strings.Trim(opts["revision"], "0123456789abcdef") != "" || d.readAsk == nil {
		return appHistoryOutput{}, appHistoryFailure("invalid_request")
	}
	ask, err := d.readAsk(ctx, id, opts["revision"])
	if err != nil {
		return appHistoryOutput{}, err
	}
	data := map[string]any{"id": strconv.FormatInt(id, 10), "revision": state.AskActionRevision(ask), "provider": ask.Provider, "conversation_id": ask.SessionID, "first": appHistoryQuote(ask.FirstQuote), "latest": appHistoryQuote(ask.LastQuote), "placement": map[string]any{"confidence": "none", "anchor_ms": 0}, "messages": []appHistoryMessage{}, "cursor": map[string]string{"before": "", "after": ""}}
	s, err := d.session(ctx, ask.Provider, ask.SessionID)
	if err != nil {
		return appHistoryOutput{}, err
	}
	at, err := appHistoryPlaceAsk(ctx, ask, s)
	if err != nil {
		return appHistoryOutput{}, appHistoryFailure("unavailable")
	}
	if at == nil {
		return appHistoryTranscriptOutput(data, false, s), nil
	}
	all, err := appHistoryMessagesWithQuote(ctx, s, []string{ask.LastQuote, ask.FirstQuote})
	if err != nil {
		return appHistoryOutput{}, err
	}
	turn := -1
	for i, t := range s.Turns {
		if appHistoryMillis(t.Started) == *at {
			turn = i
			break
		}
	}
	anchor := -1
	matched := false
	// A turn can contain hundreds of messages. Centre the peek on the actual
	// question rather than on the human prompt at the beginning of that turn.
	for _, q := range []string{ask.LastQuote, ask.FirstQuote} {
		if len(strings.TrimSpace(q)) < 16 {
			continue
		}
		for i, m := range all {
			if m.Turn == turn && m.Role == "assistant" && appHistoryContainsQuote(m.Text, q) {
				anchor = i
				matched = true
			}
		}
		if matched {
			break
		}
	}
	if anchor < 0 {
		for i, m := range all {
			if m.Turn == turn && m.Role == "assistant" {
				anchor = i
				break
			}
		}
	}
	if anchor < 0 {
		return appHistoryTranscriptOutput(data, false, s), nil
	}
	all[anchor].Anchor = true
	window, partial, err := appHistorySlice(s, all, anchor, "", "")
	if err != nil {
		return appHistoryOutput{}, err
	}
	messages := window["messages"].([]appHistoryMessage)
	confidence := "time+text"
	if !matched {
		confidence = "time"
	}
	anchorAt := all[anchor].At
	if anchorAt <= 0 {
		anchorAt = *at
	}
	data["placement"] = map[string]any{"confidence": confidence, "anchor_ms": anchorAt}
	data["messages"] = messages
	data["cursor"] = window["cursor"]
	return appHistoryTranscriptOutput(data, partial, s), nil
}
func appHistoryQuote(raw string) map[string]any {
	text, cut := appHistoryText(raw, 256<<10)
	return map[string]any{"text": text, "bytes": len(raw), "truncated": cut}
}

func appHistoryContainsQuote(text, quote string) bool {
	if len(strings.TrimSpace(quote)) < 16 {
		return false
	}
	if strings.Contains(text, quote) {
		return true
	}
	normalize := func(s string) string {
		return strings.Join(strings.Fields(strings.NewReplacer("`", "", "*", "", "_", "").Replace(s)), " ")
	}
	q := normalize(quote)
	return len(q) >= 32 && strings.Contains(normalize(text), q)
}
func appHistoryPlaceAsk(ctx context.Context, ask state.Ask, s *transcript.Session) (*int64, error) {
	at, err := navPlaceAsk(ctx, state.AskPlacement{Provider: ask.Provider, SessionID: ask.SessionID, RaisedAt: ask.RaisedAt, FirstQuote: ask.FirstQuote, LatestQuote: ask.LastQuote}, s)
	if err != nil || at != nil {
		return at, err
	}
	var found *int64
	for _, turn := range s.Turns {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if turn.Started.IsZero() || turn.Started.Unix() > ask.RaisedAt {
			continue
		}
		matched := false
		contains := func(text string) {
			matched = matched || appHistoryContainsQuote(text, ask.LastQuote) || appHistoryContainsQuote(text, ask.FirstQuote)
		}
		contains(turn.Reply)
		for _, text := range turn.Earlier {
			contains(text)
		}
		for _, item := range turn.Items {
			if item.Kind != transcript.ItemSteer {
				contains(item.Text)
			}
		}
		if matched {
			if found != nil {
				return nil, nil
			}
			value := turn.Started.UnixMilli()
			found = &value
		}
	}
	return found, nil
}
