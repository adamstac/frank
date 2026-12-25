package main

import "testing"

func TestMisspelledHelpFlagAlone(t *testing.T) {
	deps := offlineDependencies(t)
	deps.startedAs = "frank"
	for _, command := range []string{"inspect", "routes"} {
		for _, flag := range []string{"-help", "--h"} {
			checkFailure(t, []string{command, flag}, deps, 2,
				`frank: usage: unknown help flag "`+flag+`"; run "frank help `+command+"\"\n")
		}
	}
}

func TestHelpFlagWithAValue(t *testing.T) {
	deps := offlineDependencies(t)
	deps.startedAs = "frank"
	for _, command := range []string{"inspect", "routes"} {
		for _, flag := range []string{"-h=true", "--help=1", "-h=", "--help=/srv/private"} {
			checkFailure(t, []string{command, flag}, deps, 2,
				`frank: usage: help flags take no value; run "frank help `+command+"\"\n")
		}
	}
}
