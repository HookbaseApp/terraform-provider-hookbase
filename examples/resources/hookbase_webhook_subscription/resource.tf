# Subscribe endpoint to order events
resource "hookbase_webhook_subscription" "acme_order_created" {
  endpoint_id   = hookbase_webhook_endpoint.acme_orders.id
  event_type_id = hookbase_event_type.order_created.id
}

# Subscription with filter and priority
resource "hookbase_webhook_subscription" "acme_order_failed" {
  endpoint_id       = hookbase_webhook_endpoint.acme_orders.id
  event_type_id     = hookbase_event_type.order_failed.id
  filter_expression = "order.total > 100"  # JSONata, evaluated against the payload
  priority_override = 0  # Critical
}
