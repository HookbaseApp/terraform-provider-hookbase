# Filter for high-value transactions only
resource "hookbase_filter" "high_value" {
  name  = "high-value-orders"
  logic = "AND"
  conditions = jsonencode([
    {
      field    = "data.object.amount"
      operator = "greater_than"
      value    = "10000"
    },
    {
      field    = "data.object.currency"
      operator = "equals"
      value    = "usd"
    }
  ])
}

# A filter turned off. Routes that use it through filter_id, with no filter_conditions of their
# own, forward every event that passes their schema until it is turned back on.
resource "hookbase_filter" "eu_only" {
  name      = "eu-only"
  is_active = false
  conditions = jsonencode([
    {
      field    = "data.object.region"
      operator = "equals"
      value    = "eu"
    }
  ])
}
