package resources_test

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// testAccLocalDB returns HOOKBASE_TEST_DB_URL, the database behind a local API, and skips the
// test without it. Connecting a source needs a real provider key, so the connected-source test
// seeds the connection row the way a connect leaves it, which only a local database allows. It
// refuses any host but localhost.
func testAccLocalDB(t *testing.T) string {
	t.Helper()
	dbURL := os.Getenv("HOOKBASE_TEST_DB_URL")
	if dbURL == "" {
		t.Skip("HOOKBASE_TEST_DB_URL not set: the connected-source test seeds a local database")
	}
	u, err := url.Parse(dbURL)
	if err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") {
		t.Fatalf("HOOKBASE_TEST_DB_URL must point at a local database")
	}
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("psql not found")
	}
	return dbURL
}

func testAccPSQL(t *testing.T, dbURL, query string) string {
	t.Helper()
	out, err := exec.Command("psql", dbURL, "-v", "ON_ERROR_STOP=1", "-qAt", "-c", query).CombinedOutput()
	if err != nil {
		t.Fatalf("psql: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// A source created by Terraform and then connected to Stripe in the dashboard. Before 0.8.0 the
// next plan put reject_invalid_signatures, dedup_enabled and dedup_window_hours back to their old
// defaults, and every apply failed with 409 SOURCE_CONNECTED.
func TestAccSourceResource_connected(t *testing.T) {
	dbURL := testAccLocalDB(t)
	slug := fmt.Sprintf("tf-acc-src-conn-%d", acctest.RandInt())
	const src = "hookbase_source.test"
	var sourceID string

	config := func(name, extra string) string {
		return testAccProviderConfig + fmt.Sprintf(`
resource "hookbase_source" "test" {
  name           = %q
  slug           = %q
  provider_type  = "stripe"
  signing_secret = "whsec_tfacc_original"
%s
}
`, name, slug, extra)
	}

	// What a Stripe connect leaves behind (connect.ts), with a credential that isn't a key and
	// recovery off, so nothing ever calls Stripe with it.
	connect := func() {
		if !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(sourceID) {
			t.Fatalf("source id %q", sourceID)
		}
		testAccPSQL(t, dbURL, fmt.Sprintf(`
UPDATE sources SET reject_invalid_signatures = true, dedup_enabled = true, dedup_strategy = 'auto',
  dedup_window_hours = 168, dedup_custom_header = NULL WHERE id = '%[1]s';
INSERT INTO source_connections (organization_id, source_id, provider, environment, status, credential_enc,
  credential_hint, remote_url, reconcile_enabled)
SELECT organization_id, id, 'stripe', 'test', 'active', 'tfacc-not-a-key', 'rk_test_…tfac', 'http://localhost/tfacc', false
FROM sources WHERE id = '%[1]s';`, sourceID))
	}
	t.Cleanup(func() {
		if sourceID != "" {
			testAccPSQL(t, dbURL, fmt.Sprintf(
				`DELETE FROM source_connections WHERE credential_enc = 'tfacc-not-a-key' AND (source_id = '%s' OR source_id IS NULL)`, sourceID))
		}
	})

	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: config("tf-acc-connected", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(src, "reject_invalid_signatures", "false"),
					resource.TestCheckResourceAttr(src, "dedup_window_hours", "24"),
					resource.TestCheckNoResourceAttr(src, "provider_connection.provider"),
					func(s *terraform.State) error {
						sourceID = s.RootModule().Resources[src].Primary.ID
						return nil
					},
				),
			},
			// Connected outside Terraform: the unchanged configuration plans no changes.
			{
				PreConfig: connect,
				Config:    config("tf-acc-connected", ""),
				PlanOnly:  true,
			},
			// A change to a setting the connection holds is an error at plan time, naming the fix.
			{
				Config:      config("tf-acc-connected", "  dedup_window_hours = 24"),
				ExpectError: regexp.MustCompile(`set it to 168`),
			},
			{
				Config:      strings.Replace(config("tf-acc-connected", ""), "whsec_tfacc_original", "whsec_tfacc_other", 1),
				ExpectError: regexp.MustCompile(`Remove signing_secret`),
			},
			// Any other change applies: the PATCH carries the connected values, which the API allows.
			{
				Config: config("tf-acc-connected-renamed", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(src, "name", "tf-acc-connected-renamed"),
					resource.TestCheckResourceAttr(src, "reject_invalid_signatures", "true"),
					resource.TestCheckResourceAttr(src, "dedup_enabled", "true"),
					resource.TestCheckResourceAttr(src, "dedup_window_hours", "168"),
					resource.TestCheckResourceAttr(src, "provider_connection.provider", "stripe"),
					resource.TestCheckResourceAttr(src, "provider_connection.reconcile_enabled", "false"),
				),
			},
		},
	})
}
