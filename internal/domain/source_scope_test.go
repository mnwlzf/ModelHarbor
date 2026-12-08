package domain

import (
	"testing"
)

// chan3 is one (site, account, upstream key) triple as the planner sees it: ids
// for the stored scope and names for the rule-based scope.
type chan3 struct {
	site, account, token             int64
	siteName, accountName, tokenName string
}

func triple(site, account, token int64, siteName, accountName, tokenName string) chan3 {
	return chan3{site: site, account: account, token: token, siteName: siteName, accountName: accountName, tokenName: tokenName}
}

func (c chan3) allowedBy(p KeyPolicy) bool {
	return p.AllowsSource(c.site, c.account, c.token, c.siteName, c.accountName, c.tokenName)
}

// The three levels are a UNION: every selected node is its own branch. The matrix
// below is the acceptance spec for a distributed key's source scope — it is the
// list of combinations the issuance tree can produce, plus the ones a script can.
//
// Before this rule, the lists were intersected, so "site A + an account of site B"
// matched nothing at all and such a key could not serve a single request.
func TestAllowsSourceMatchesAnySelectedBranch(t *testing.T) {
	var (
		siteA, siteB       int64 = 1, 2
		accountA, accountB int64 = 11, 22
		keyA, keyB         int64 = 111, 222
		keyA2              int64 = 112
	)
	siteAKey := triple(siteA, accountA, keyA, "站点一", "账号一", "ds-main")
	siteASpare := triple(siteA, accountA, keyA2, "站点一", "账号一", "ds-spare")
	siteBKey := triple(siteB, accountB, keyB, "站点二", "账号二", "other-key")

	cases := []struct {
		name   string
		policy KeyPolicy
		want   map[string]bool
	}{
		{"empty selection authorizes everything", KeyPolicy{}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": true,
		}},
		{"one site", KeyPolicy{SiteIDs: []int64{siteA}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": false,
		}},
		{"two sites", KeyPolicy{SiteIDs: []int64{siteA, siteB}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": true,
		}},
		{"one account", KeyPolicy{AccountIDs: []int64{accountA}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": false,
		}},
		{"one key", KeyPolicy{TokenIDs: []int64{keyB}}, map[string]bool{
			"siteA": false, "siteASpare": false, "siteB": true,
		}},
		// The reported defect: a site plus another site's account used to be empty.
		{"site A plus an account of site B", KeyPolicy{SiteIDs: []int64{siteA}, AccountIDs: []int64{accountB}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": true,
		}},
		{"two sites plus an account of one of them", KeyPolicy{SiteIDs: []int64{siteA, siteB}, AccountIDs: []int64{accountB}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": true,
		}},
		// A selected parent covers its children, so the child adds nothing.
		{"site A plus one of its keys", KeyPolicy{SiteIDs: []int64{siteA}, TokenIDs: []int64{keyA}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": false,
		}},
		{"account A plus one of its keys", KeyPolicy{AccountIDs: []int64{accountA}, TokenIDs: []int64{keyA}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": false,
		}},
		// Two different accounts are two branches.
		{"account A plus a key of site B", KeyPolicy{AccountIDs: []int64{accountA}, TokenIDs: []int64{keyB}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": true,
		}},
		{"keys of two different sites", KeyPolicy{TokenIDs: []int64{keyA, keyB}}, map[string]bool{
			"siteA": true, "siteASpare": false, "siteB": true,
		}},
		// Name rules are the source-side twin of the model pattern scope: a rule
		// keeps admitting whatever appears later.
		{"name rule on the key", KeyPolicy{SourceRules: SourceRules{Token: []string{"ds-*"}}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": false,
		}},
		{"name rule on the site", KeyPolicy{SourceRules: SourceRules{Site: []string{"站点*"}}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": true,
		}},
		{"name rule plus a key id", KeyPolicy{SourceRules: SourceRules{Token: []string{"ds-*"}}, TokenIDs: []int64{keyB}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": true,
		}},
		// A pattern is anchored: it authorizes exactly the names it describes.
		{"bare pattern is not a prefix", KeyPolicy{SourceRules: SourceRules{Account: []string{"账号"}}}, map[string]bool{
			"siteA": false, "siteASpare": false, "siteB": false,
		}},
		{"regex rule", KeyPolicy{SourceRules: SourceRules{Token: []string{`re:^ds-(main|spare)$`}}}, map[string]bool{
			"siteA": true, "siteASpare": true, "siteB": false,
		}},
		{"regex rule that matches nothing yet", KeyPolicy{SourceRules: SourceRules{Token: []string{`re:^gpt-6\.1`}}}, map[string]bool{
			"siteA": false, "siteASpare": false, "siteB": false,
		}},
	}
	for _, tc := range cases {
		for _, c := range []struct {
			key string
			tr  chan3
		}{{"siteA", siteAKey}, {"siteASpare", siteASpare}, {"siteB", siteBKey}} {
			if got := c.tr.allowedBy(tc.policy); got != tc.want[c.key] {
				t.Fatalf("%s: %s = %v, want %v", tc.name, c.key, got, tc.want[c.key])
			}
		}
	}
}

// An unparsable rule is refused at save time instead of silently authorizing
// nothing, and an empty selection is not "no source" but "any source".
func TestSourceRulesNormalizeValidation(t *testing.T) {
	if _, err := (SourceRules{Token: []string{" ds-* ", ""}}).Normalize(); err == nil {
		t.Fatal("an empty rule must be refused")
	}
	if _, err := (SourceRules{Site: []string{"re:(unclosed"}}).Normalize(); err == nil {
		t.Fatal("an invalid regexp must be refused")
	}
	got, err := (SourceRules{Account: []string{" 账号一 ", "账号一"}}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Account) != 1 || got.Account[0] != "账号一" {
		t.Fatalf("rules are not trimmed and de-duplicated: %+v", got)
	}
	if !(SourceRules{}).Empty() {
		t.Fatal("an empty rule set must report empty")
	}
	if (KeyPolicy{}).SourceRestricted() {
		t.Fatal("an empty policy must not restrict sources")
	}
	if !(KeyPolicy{SourceRules: SourceRules{Site: []string{"a"}}}).SourceRestricted() {
		t.Fatal("a name rule must count as a restriction")
	}
	if _, err := (SourceRules{Site: make([]string, maxSourceRulesPerLevel+1)}).Normalize(); err == nil {
		t.Fatal("an oversized rule list must be refused")
	}
}
