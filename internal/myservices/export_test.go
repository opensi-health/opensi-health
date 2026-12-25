package myservices

// Wait returns when no check is running.
func (r *Runner) Wait() { r.running.Wait() }
