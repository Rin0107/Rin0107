// プロフィールの統計の SVG を作る。GitHub Actions が毎日動かし、output ブランチに置く。
//
//	GITHUB_TOKEN=... go run . -login Rin0107 -out ../out
//
// 数えるもの (今年、日本時間):
//   - コミット: 今年の commit contributions の数
//   - 今年の貢献の合計: ほかの人の public の repo に今年出した PR と issue の数
//   - 今年の最長連続コミット日数: コミットのあった日の、いちばん長い連続
//   - 言語: 自分の public の repo (fork を除く) のコードの量の割合
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var token string

func main() {
	login := flag.String("login", "Rin0107", "GitHub のユーザー名")
	out := flag.String("out", "out", "SVG を書き出すフォルダ")
	flag.Parse()
	token = os.Getenv("GITHUB_TOKEN")
	if token == "" {
		log.Fatal("GITHUB_TOKEN がありません")
	}

	jst := time.FixedZone("JST", 9*60*60)
	now := time.Now().In(jst)
	from := time.Date(now.Year(), 1, 1, 0, 0, 0, 0, jst)

	commits, streak := commitStats(*login, from)
	others := othersCount(*login, from)
	langs := languages(*login)

	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	for name, th := range themes {
		write(filepath.Join(*out, "stats-"+name+".svg"), statsSVG(th, now.Year(), commits, others, streak))
		write(filepath.Join(*out, "langs-"+name+".svg"), langsSVG(th, langs))
	}
	log.Printf("commits=%d others=%d streak=%d langs=%d", commits, others, streak, len(langs))
}

// ---- GitHub API ----

func call(method, u string, body any, v any) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, u, r)
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Authorization", "bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		log.Fatalf("%s %s: %d %s", method, u, res.StatusCode, b)
	}
	if err := json.Unmarshal(b, v); err != nil {
		log.Fatal(err)
	}
}

func graphql(query string, vars map[string]any, v any) {
	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	call("POST", "https://api.github.com/graphql", map[string]any{"query": query, "variables": vars}, &res)
	if len(res.Errors) > 0 {
		log.Fatalf("graphql: %s", res.Errors[0].Message)
	}
	if err := json.Unmarshal(res.Data, v); err != nil {
		log.Fatal(err)
	}
}

const commitQuery = `query($login:String!,$from:DateTime!,$after:String){
  user(login:$login){contributionsCollection(from:$from){
    totalCommitContributions
    commitContributionsByRepository(maxRepositories:100){
      repository{nameWithOwner}
      contributions(first:100,after:$after){pageInfo{hasNextPage endCursor} nodes{occurredAt}}
    }}}}`

type commitResp struct {
	User struct {
		ContributionsCollection struct {
			TotalCommitContributions        int
			CommitContributionsByRepository []struct {
				Repository    struct{ NameWithOwner string }
				Contributions struct {
					PageInfo struct {
						HasNextPage bool
						EndCursor   string
					}
					Nodes []struct{ OccurredAt string }
				}
			}
		}
	}
}

// commitStats は今年のコミット数と、コミットのあった日のいちばん長い連続を返す。
func commitStats(login string, from time.Time) (int, int) {
	vars := map[string]any{"login": login, "from": from.Format(time.RFC3339)}
	var first commitResp
	graphql(commitQuery, vars, &first)
	cc := first.User.ContributionsCollection
	days := map[string]bool{}
	for _, r := range cc.CommitContributionsByRepository {
		c := r.Contributions
		for {
			for _, n := range c.Nodes {
				days[n.OccurredAt[:10]] = true
			}
			if !c.PageInfo.HasNextPage {
				break
			}
			// 続きは同じ問い合わせを cursor つきで送り、同じ repo の分だけ使う
			vars["after"] = c.PageInfo.EndCursor
			var next commitResp
			graphql(commitQuery, vars, &next)
			delete(vars, "after")
			found := false
			for _, nr := range next.User.ContributionsCollection.CommitContributionsByRepository {
				if nr.Repository.NameWithOwner == r.Repository.NameWithOwner {
					c, found = nr.Contributions, true
					break
				}
			}
			if !found {
				break
			}
		}
	}
	return cc.TotalCommitContributions, longestRun(days)
}

func longestRun(days map[string]bool) int {
	list := make([]string, 0, len(days))
	for d := range days {
		list = append(list, d)
	}
	sort.Strings(list)
	best, run := 0, 0
	var prev time.Time
	for _, s := range list {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			continue
		}
		if run > 0 && t.Sub(prev) == 24*time.Hour {
			run++
		} else {
			run = 1
		}
		best = max(best, run)
		prev = t
	}
	return best
}

// othersCount は、ほかの人の public の repo に今年出した PR と issue の数。
func othersCount(login string, from time.Time) int {
	n := 0
	for _, kind := range []string{"is:pr", "is:issue"} {
		q := fmt.Sprintf("%s author:%s -user:%s is:public created:>=%s", kind, login, login, from.Format("2006-01-02"))
		var res struct {
			TotalCount int `json:"total_count"`
		}
		call("GET", "https://api.github.com/search/issues?per_page=1&q="+url.QueryEscape(q), nil, &res)
		n += res.TotalCount
	}
	return n
}

type lang struct {
	Name  string
	Color string
	Size  int
}

func languages(login string) []lang {
	var res struct {
		User struct {
			Repositories struct {
				Nodes []struct {
					Languages struct {
						Edges []struct {
							Size int
							Node struct{ Name, Color string }
						}
					}
				}
			}
		}
	}
	graphql(`query($login:String!){user(login:$login){repositories(ownerAffiliations:OWNER,isFork:false,privacy:PUBLIC,first:100){
	  nodes{languages(first:20){edges{size node{name color}}}}}}}`, map[string]any{"login": login}, &res)
	sum := map[string]*lang{}
	for _, r := range res.User.Repositories.Nodes {
		for _, e := range r.Languages.Edges {
			l, ok := sum[e.Node.Name]
			if !ok {
				l = &lang{Name: e.Node.Name, Color: e.Node.Color}
				sum[e.Node.Name] = l
			}
			l.Size += e.Size
		}
	}
	list := make([]lang, 0, len(sum))
	for _, l := range sum {
		if l.Color == "" {
			l.Color = "#8b949e"
		}
		list = append(list, *l)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Size > list[j].Size })
	// 上位 5 つと、残りを「その他」にまとめる
	if len(list) > 6 {
		rest := lang{Name: "その他", Color: "#8b949e"}
		for _, l := range list[5:] {
			rest.Size += l.Size
		}
		list = append(list[:5], rest)
	}
	return list
}

// ---- SVG ----

// 色はポートフォリオ (rin0107.github.io) の style.css に合わせる
type theme struct{ bg, fg, muted, line, accent string }

var themes = map[string]theme{
	"light": {"#ffffff", "#1c1c1a", "#5c5c57", "#d9d8d2", "#3346a8"},
	"dark":  {"#121211", "#f2f1ec", "#b3b2aa", "#3a3a36", "#a9b5f5"},
}

const font = `font-family="'Zen Kaku Gothic New','Hiragino Sans','Yu Gothic','Noto Sans JP',system-ui,sans-serif"`

const cardW, cardH = 420, 210

func frame(th theme, title, body string) string {
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="%s" %s>
<rect x="0.5" y="0.5" width="%d" height="%d" rx="10" fill="%s" stroke="%s"/>
<text x="24" y="44" font-size="22" font-weight="700" fill="%s">%s</text>
%s</svg>
`, cardW, cardH, cardW, cardH, html.EscapeString(title), font, cardW-1, cardH-1, th.bg, th.line, th.accent, html.EscapeString(title), body)
}

func statsSVG(th theme, year, commits, others, streak int) string {
	rows := [][2]string{
		{"コミット", comma(commits)},
		{"今年の貢献の合計", comma(others)},
		{"今年の最長連続コミット日数", comma(streak) + " 日"},
	}
	var b strings.Builder
	for i, r := range rows {
		y := 96 + i*40
		fmt.Fprintf(&b, `<text x="24" y="%d" font-size="18" fill="%s">%s</text>`, y, th.muted, html.EscapeString(r[0]))
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="22" font-weight="700" fill="%s" text-anchor="end">%s</text>`+"\n", cardW-24, y, th.fg, html.EscapeString(r[1]))
	}
	return frame(th, fmt.Sprint(year), b.String())
}

func langsSVG(th theme, langs []lang) string {
	total := 0
	for _, l := range langs {
		total += l.Size
	}
	var b strings.Builder
	barW := float64(cardW - 48)
	fmt.Fprintf(&b, `<clipPath id="r"><rect x="24" y="64" width="%.0f" height="14" rx="7"/></clipPath><g clip-path="url(#r)">`, barW)
	x := 24.0
	for _, l := range langs {
		w := barW * float64(l.Size) / float64(max(total, 1))
		fmt.Fprintf(&b, `<rect x="%.2f" y="64" width="%.2f" height="14" fill="%s"/>`, x, w, html.EscapeString(l.Color))
		x += w
	}
	b.WriteString("</g>\n")
	for i, l := range langs {
		cx := 24 + (i%2)*186
		cy := 120 + (i/2)*32
		pct := 100 * float64(l.Size) / float64(max(total, 1))
		fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="7" fill="%s"/><text x="%d" y="%d" font-size="17" fill="%s">%s <tspan fill="%s">%.1f%%</tspan></text>`+"\n",
			cx+7, cy-6, html.EscapeString(l.Color), cx+20, cy, th.fg, html.EscapeString(l.Name), th.muted, pct)
	}
	return frame(th, "Languages", b.String())
}

func comma(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func write(path, s string) {
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		log.Fatal(err)
	}
}
