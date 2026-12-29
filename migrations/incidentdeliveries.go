package migrations

// incidentDeliveriesKey indexes the deliveries of an incident by time: a
// server that starts asks who has one about it since a change.
const incidentDeliveriesKey = 20261229010003

var incidentDeliveries = []string{
	`ALTER TABLE alert_deliveries ADD KEY ix_alert_deliveries_incident (incident_id, created_at), ALGORITHM=INPLACE, LOCK=NONE`,
}
