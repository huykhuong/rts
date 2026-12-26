package voice

// What may be stored: the checks each field of a voice goes through, and the
// comparisons that decide whether two of them are the same.

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"rts/index"
)

const (
	// MaxParaphraseChars keeps a voice to one line. Longer is refused rather
	// than cut: half of what somebody said can mean the opposite.
	MaxParaphraseChars = 200

	maxReasonChars  = 200
	maxFeatureChars = 80
	maxWhoChars     = 40
	maxLinkChars    = 500
)

const dateLayout = "2006-01-02"

// oneLine makes text safe to print inside a line: every run of whitespace,
// line breaks included, becomes one space, and what has no visible form
// (control characters, terminal escapes, direction overrides) is dropped.
// It runs on the way in and again on the way out, since the file can be
// edited by hand.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsPrint(r):
			return r
		}
		return -1
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func sameName(a, b string) bool {
	return strings.EqualFold(oneLine(a), oneLine(b))
}

// checkDate returns a problem with a YYYY-MM-DD date, or "". Today is the
// reader's own day: a date after it is a mistake, and a search date in the
// future would hide everything said until then.
func checkDate(field, date string, now time.Time) string {
	if date == "" {
		return field + " is missing: when it was said, as YYYY-MM-DD"
	}
	if _, err := time.Parse(dateLayout, date); err != nil {
		return fmt.Sprintf("%s %q must be a date written YYYY-MM-DD", field, clip(date))
	}
	if today := now.Format(dateLayout); date > today {
		return fmt.Sprintf("%s %s is in the future (today is %s)", field, date, today)
	}
	return ""
}

// checkText returns a problem with a line of prose, or "".
func checkText(field, text string, max int) string {
	if text == "" {
		return field + " is missing"
	}
	if n := utf8.RuneCountInString(text); n > max {
		return fmt.Sprintf("%s is %d characters, at most %d: say it shorter", field, n, max)
	}
	return ""
}

// checkWho accepts one word of letters, which is what a first name is and a
// full name, a handle or an email address is not.
func checkWho(who string) string {
	if who == "" {
		return "who is missing: the first name of the person who said it"
	}
	for i, r := range who {
		if !unicode.IsLetter(r) && (i == 0 || !unicode.IsMark(r) && !strings.ContainsRune("-'’.", r)) {
			return fmt.Sprintf("who %q must be a first name only: one word, letters (join a double name with a hyphen)", clip(who))
		}
	}
	return checkText("who", who, maxWhoChars)
}

// ticketPattern is a Linear ticket id: DEV-123, DEV2-194.
var ticketPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

// slackChannelPattern is the id of a Slack channel. Direct messages begin
// with D, and group DMs and older private channels with G.
var slackChannelPattern = regexp.MustCompile(`^C[A-Z0-9]+$`)

// checkLink returns a problem with a voice's link, or "".
//
// Only what the link itself shows can be refused. Newer private channels
// have a C id like public ones, and nothing here can tell them apart.
func checkLink(link string) string {
	if link == "" {
		return "link is missing: without one nobody can check the voice, so send the link to the message, ticket or comment it was said in"
	}
	lower := strings.ToLower(link)
	if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
		return "link must be a full http or https address"
	}
	for _, r := range link {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune(`<>"|\`, r) {
			return "link must be the bare address, with no spaces, line breaks, quotes or brackets"
		}
	}
	if len(link) > maxLinkChars {
		return fmt.Sprintf("link is %d characters, at most %d", len(link), maxLinkChars)
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" {
		return "link is not a valid address"
	}
	if u.User != nil {
		return "link must not hold a user name or password"
	}

	switch {
	case isSlack(u):
		channels := slackChannels(u)
		named := len(channels) > 0
		for _, c := range channels {
			switch {
			case strings.HasPrefix(c, "D"):
				return "link is to a direct message: voices come from public channels and Linear only"
			case strings.HasPrefix(c, "G"):
				return "link is to a group DM or a private channel: voices come from public channels and Linear only"
			}
			named = named && slackChannelPattern.MatchString(c)
		}
		if !named {
			return "link does not show which Slack channel it is in: send the message's own link (Copy link), which has /archives/C... in it"
		}
	case !isLinear(u):
		return "link must be to a public Slack channel or to Linear: voices are kept from nowhere else"
	}
	return ""
}

func host(u *url.URL) string {
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func isSlack(u *url.URL) bool {
	return host(u) == "slack.com" || strings.HasSuffix(host(u), ".slack.com")
}

func isLinear(u *url.URL) bool { return host(u) == "linear.app" }

// slackChannels returns every conversation id a Slack link names, upper-cased:
// in a message link (/archives/C..., with cid= when it is in a thread), in the
// web client (/client/T.../C...), and in a redirect (channel=).
func slackChannels(u *url.URL) []string {
	var ids []string
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, s := range segments {
		switch strings.ToLower(s) {
		case "archives", "messages":
			if i+1 < len(segments) {
				ids = append(ids, segments[i+1])
			}
		case "client":
			if i+2 < len(segments) {
				ids = append(ids, segments[i+2])
			}
		}
	}
	for key, values := range u.Query() {
		if k := strings.ToLower(key); k == "cid" || k == "channel" {
			ids = append(ids, values...)
		}
	}
	for i := range ids {
		ids[i] = strings.ToUpper(ids[i])
	}
	return ids
}

// linkKey is what a link points at, for telling whether two are the same.
// The same Slack message is linked with and without its thread's parameters,
// and a Linear ticket's address ends in its title, which changes.
func linkKey(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return link
	}
	path := strings.ToLower(strings.Trim(u.Path, "/"))
	if isSlack(u) && strings.HasPrefix(path, "archives/") {
		return "slack " + path
	}
	if parts := strings.Split(path, "/"); isLinear(u) && len(parts) >= 3 && parts[1] == "issue" {
		return "linear " + strings.Join(parts[:3], "/") + "#" + u.Fragment
	}
	return host(u) + "/" + path + "?" + u.RawQuery + "#" + u.Fragment
}

// sourceKey is who said something where: one person in one message, ticket
// or comment.
func (v *Voice) sourceKey() string {
	return linkKey(v.Link) + "\x00" + strings.ToLower(oneLine(v.Who))
}

// key identifies a voice within its feature. The words are part of it
// because one person can make two points in one place, and a name alone does
// not tell two Juliens apart.
func (v *Voice) key() string {
	words := strings.TrimRight(strings.ToLower(oneLine(v.Paraphrase)), ".! ")
	return v.sourceKey() + "\x00" + words
}

// nearNames returns the known names a feature may have been meant as: those
// a typo away, then those sharing the most words.
func nearNames(want string, known []string) []string {
	const (
		most = 5
		typo = 100 // outranks any number of shared words
	)

	want = strings.ToLower(oneLine(want))
	typos := 1
	if len(want) > 4 {
		typos = max(2, len(want)/4)
	}

	score := map[string]int{}
	var near []string
	for _, name := range known {
		name = oneLine(name)
		got := strings.ToLower(name)
		n := sharedWords(got, want)
		if index.EditDistance(got, want, typos) <= typos {
			n += typo
		}
		if _, seen := score[got]; seen || n == 0 {
			continue
		}
		score[got] = n
		near = append(near, name)
	}
	sort.SliceStable(near, func(i, j int) bool {
		return score[strings.ToLower(near[i])] > score[strings.ToLower(near[j])]
	})
	return near[:min(len(near), most)]
}

// sharedWords counts the words of a that b has too. A word of four letters
// or more also counts when it begins the other ("template", "templates").
func sharedWords(a, b string) int {
	n := 0
	for _, x := range strings.Fields(a) {
		for _, y := range strings.Fields(b) {
			if x == y || min(len(x), len(y)) >= 4 && (strings.HasPrefix(x, y) || strings.HasPrefix(y, x)) {
				n++
				break
			}
		}
	}
	return n
}

// clip shortens a value quoted back in a message.
func clip(s string) string {
	r := []rune(oneLine(s))
	if len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return string(r)
}
