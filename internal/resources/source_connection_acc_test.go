package resources_test

import (
	"fmt"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// hookbase_source_connection against a local API, without a provider. Every credential_wo here is
// malformed, so the API refuses it before calling Stripe: a connect fails with Stripe's key-format
// error, and the import and the updates pass only because the resource never sends the key when it
// shouldn't. The connection itself is seeded in the local database, as a connect leaves it.
func TestAccSourceConnectionResource_local(t *testing.T) {
	dbURL := testAccLocalDB(t)
	slug := fmt.Sprintf("tf-acc-conn-%d", acctest.RandInt())
	const conn = "hookbase_source_connection.test"
	var sourceID string

	source := fmt.Sprintf(`
resource "hookbase_source" "test" {
  name          = "tf-acc-connection"
  slug          = %q
  provider_type = "stripe"
}
`, slug)
	connection := func(extra string) string {
		return testAccProviderConfig + source + fmt.Sprintf(`
resource "hookbase_source_connection" "test" {
  source_id             = hookbase_source.test.id
  provider_type         = "stripe"
  credential_wo         = "not-a-stripe-key"
  credential_wo_version = 1
%s}
`, extra)
	}

	seed := func() {
		if !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(sourceID) {
			t.Fatalf("source id %q", sourceID)
		}
		testAccPSQL(t, dbURL, fmt.Sprintf(`
UPDATE sources SET reject_invalid_signatures = true, dedup_enabled = true, dedup_strategy = 'auto',
  dedup_window_hours = 168, dedup_custom_header = NULL WHERE id = '%[1]s';
INSERT INTO source_connections (organization_id, source_id, provider, environment, status, credential_enc,
  credential_hint, remote_url, reconcile_enabled, remote_config)
SELECT organization_id, id, 'stripe', 'test', 'active', 'tfacc-not-a-key', 'rk_test_…tfac', 'http://localhost/tfacc',
  false, '{"events": ["invoice.paid"]}'::jsonb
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
			// The source alone.
			{
				Config: testAccProviderConfig + source,
				Check: func(s *terraform.State) error {
					sourceID = s.RootModule().Resources["hookbase_source.test"].Primary.ID
					return nil
				},
			},
			// A connect sends the key, and the API's error comes back without it.
			{
				Config:      connection(""),
				ExpectError: regexp.MustCompile(`Stripe restricted keys start with rk_live_ or rk_test_`),
			},
			// Connected outside Terraform, then imported by source ID.
			{
				PreConfig:          seed,
				Config:             connection("  reconcile_enabled = false\n  events = [\"invoice.paid\"]\n"),
				ResourceName:       conn,
				ImportState:        true,
				ImportStatePersist: true,
				ImportStateIdFunc:  func(*terraform.State) (string, error) { return sourceID, nil },
				ImportStateCheck: func(states []*terraform.InstanceState) error {
					// The state holds the source too; the connection is the one with a source_id.
					var a map[string]string
					for _, st := range states {
						if st.Attributes["source_id"] != "" {
							a = st.Attributes
						}
					}
					if a == nil {
						return fmt.Errorf("no connection among %d imported instances", len(states))
					}
					if a["source_id"] != sourceID || a["provider_type"] != "stripe" || a["environment"] != "test" {
						return fmt.Errorf("imported %v", a)
					}
					if _, ok := a["credential_wo"]; ok && a["credential_wo"] != "" {
						return fmt.Errorf("credential_wo in state")
					}
					return nil
				},
			},
			// The first apply after the import records the version and events without sending the
			// key (sending it would fail: it is malformed).
			{
				Config: connection("  reconcile_enabled = false\n  events = [\"invoice.paid\"]\n"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(conn, "credential_wo_version", "1"),
					resource.TestCheckResourceAttr(conn, "credential_hint", "rk_test_…tfac"),
					resource.TestCheckResourceAttr(conn, "status", "active"),
					resource.TestCheckResourceAttr(conn, "reconcile_enabled", "false"),
					resource.TestCheckResourceAttr(conn, "events.#", "1"),
					resource.TestCheckNoResourceAttr(conn, "credential_wo"),
					resource.TestCheckResourceAttr("hookbase_source.test", "provider_connection.provider", "stripe"),
				),
			},
			// Then nothing to change.
			{
				Config:   connection("  reconcile_enabled = false\n  events = [\"invoice.paid\"]\n"),
				PlanOnly: true,
			},
			// reconcile_enabled changes in place, without the key.
			{
				Config: connection("  reconcile_enabled = true\n  events = [\"invoice.paid\"]\n"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(conn, "reconcile_enabled", "true"),
					func(*terraform.State) error {
						got := testAccPSQL(t, dbURL, fmt.Sprintf(
							`SELECT reconcile_enabled::text || ' ' || credential_enc FROM source_connections WHERE source_id = '%s'`, sourceID))
						if got != "true tfacc-not-a-key" {
							return fmt.Errorf("connection row = %q", got)
						}
						return nil
					},
				),
			},
			// Disconnected outside Terraform: the refresh drops it, and the next plan connects again.
			{
				PreConfig: func() {
					testAccPSQL(t, dbURL, fmt.Sprintf(`DELETE FROM source_connections WHERE source_id = '%s'`, sourceID))
				},
				Config:             connection("  reconcile_enabled = true\n  events = [\"invoice.paid\"]\n"),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			// Removed from the configuration.
			{
				Config: testAccProviderConfig + source,
			},
		},
	})
}
