# A Stripe source that Hookbase connects to Stripe. The connection issues the source's signing
# secret and holds its signature and duplicate settings, so the source leaves them out.
resource "hookbase_source" "stripe" {
  name          = "stripe-production"
  slug          = "stripe-prod"
  provider_type = "stripe"
}

resource "hookbase_source_connection" "stripe" {
  source_id     = hookbase_source.stripe.id
  provider_type = "stripe"

  # A restricted key (rk_live_ or rk_test_) with Webhook Endpoints: Write and Events: Read.
  # Write-only: Terraform sends it and never stores it. Bump the version to send a new key.
  credential_wo         = var.stripe_restricted_key
  credential_wo_version = 1

  events = ["checkout.session.completed", "invoice.paid", "invoice.payment_failed"]
}

# GitHub: a fine-grained personal access token limited to the repository, with Webhooks: Read and
# write. Use github_organization instead for an organization webhook.
resource "hookbase_source_connection" "github" {
  source_id             = hookbase_source.github.id
  provider_type         = "github"
  credential_wo         = var.github_webhook_token
  credential_wo_version = 1
  github_repository     = "acme/api"
  events                = ["push", "pull_request"]

  # Recovery of missed events needs a Pro or Business plan; turn it off on others.
  reconcile_enabled = false
}

variable "stripe_restricted_key" {
  type      = string
  sensitive = true
  ephemeral = true
}

variable "github_webhook_token" {
  type      = string
  sensitive = true
  ephemeral = true
}
