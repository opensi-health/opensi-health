// Command loadtest measures what checking many services costs: the processor,
// the memory, the database and how late the checks run. It runs the real
// runner, the real https client and a real MySQL against sites of its own on
// this machine. scripts/loadtest.sh starts it inside the limits of the
// production container.
//
//	loadtest sites -roots FILE
//	loadtest pages -roots FILE
//	loadtest run   -roots FILE -dsn DSN -n 10000 -every 5m -for 75s
package main

import (
	"flag"
	"log"
	"os"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: loadtest sites|pages|run")
	}

	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	roots := fs.String("roots", "/tmp/loadtest-roots.pem", "file of the fake sites' root certificates")

	var o options

	fs.StringVar(&o.dsn, "dsn", "", "MySQL, e.g. user:pass@tcp(127.0.0.1:3306)/opensi_load")
	fs.IntVar(&o.n, "n", 1000, "services")
	fs.DurationVar(&o.every, "every", 5*time.Minute, "how often each is checked")
	fs.DurationVar(&o.lasts, "for", 75*time.Second, "how long to measure")
	fs.DurationVar(&o.warm, "warm", 10*time.Second, "how long to run before measuring")
	fs.IntVar(&o.ballast, "ballast", 0, "MB of live memory held beside, for what the website itself needs")
	fs.StringVar(&o.do, "do", "", "make every site down|slow|500 half-way through")
	fs.StringVar(&o.profile, "profile", "", "write a processor profile here")

	fs.StringVar(&o.limit.dir, "cgroup", "", "directory of the control group whose processor time is limited while measuring")
	fs.IntVar(&o.limit.percent, "cpu", 15, "that limit, in percent of one processor")

	_ = fs.Parse(os.Args[2:])
	o.roots = *roots

	switch os.Args[1] {
	case "sites":
		sites(*roots)
	case "pages":
		pages(*roots)
	case "run":
		run(o)
	default:
		log.Fatal("usage: loadtest sites|pages|run")
	}
}
