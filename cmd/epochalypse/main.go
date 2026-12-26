package main

import (
	"log"
	"os"

	"github.com/Crank-Git/epochalypse/internal/command"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	os.Exit(command.Run(os.Args[1:], os.Stdout, os.Stderr))
}
