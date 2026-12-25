package notify

import "github.com/opensi-health/opensi-health/internal/myservices"

// tellsTheRunner wires the dispatcher to the runner as the program does.
func tellsTheRunner(d *Dispatcher, r *myservices.Runner) {
	d.o.Told, d.o.Watched = r.EndTold, r.Watches
}
