// Package main implements the YASS Hardware-in-the-Loop (HIL) test CLI
// for physical validation of Yandex Station Lite (yandexmicro).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/OpenYAS/yass"
)

type HILReport struct {
	Device  string           `json:"device"`
	Summary HILSummary       `json:"summary"`
	Results []ScenarioResult `json:"results"`
}

type HILSummary struct {
	Total        int `json:"total"`
	Passed       int `json:"passed"`
	Failed       int `json:"failed"`
	Blocked      int `json:"blocked"`
	Skipped      int `json:"skipped"`
	Inconclusive int `json:"inconclusive"`
}

func main() {
	exitCode := runHIL(os.Args[1:], os.Stdout, os.Stderr)
	os.Exit(exitCode)
}

func runHIL(args []string, stdout, stderr io.Writer) (exitCode int) {
	fs := flag.NewFlagSet("hil-test", flag.ContinueOnError)
	fs.SetOutput(stderr)

	scenarioFlag := fs.String("scenario", "all", "Scenario ID to run ('all', 'readonly', or specific ID)")
	readonlyFlag := fs.Bool("readonly", false, "Run only read-only scenarios (no hardware state changes)")
	listFlag := fs.Bool("list", false, "List available scenarios and exit")
	allowHwFlag := fs.Bool("allow-hardware-changes", false, "Explicit authorization to run state-changing hardware tests")
	jsonFlag := fs.Bool("json", false, "Output results in JSON format")
	mockFlag := fs.Bool("mock", false, "Run in mock hardware mode for development and testing")

	if err := fs.Parse(args); err != nil {
		return 1
	}

	scenarios := getScenarios()

	if *listFlag {
		fmt.Fprintln(stdout, "Available YASS HIL Scenarios:")
		for _, sc := range scenarios {
			stateType := "READ-ONLY"
			if sc.StateChanging {
				stateType = "STATE-CHANGING"
			}
			fmt.Fprintf(stdout, "  %-16s [%-14s] %s\n", sc.ID, stateType, sc.Name)
			fmt.Fprintf(stdout, "                   %s (timeout %v)\n", sc.Description, sc.Timeout)
		}
		return 0
	}

	if *readonlyFlag {
		*scenarioFlag = "readonly"
	}

	var toRun []Scenario
	for _, sc := range scenarios {
		if *scenarioFlag == "all" {
			toRun = append(toRun, sc)
		} else if *scenarioFlag == "readonly" {
			if !sc.StateChanging {
				toRun = append(toRun, sc)
			}
		} else if strings.EqualFold(sc.ID, *scenarioFlag) {
			toRun = append(toRun, sc)
		}
	}

	if len(toRun) == 0 {
		fmt.Fprintf(stderr, "Unknown scenario '%s'. Run with -list to see available scenarios.\n", *scenarioFlag)
		return 1
	}

	// For JSON output, direct any internal logs to stderr so stdout is 100% pure JSON
	var instLogger *log.Logger
	if *jsonFlag {
		instLogger = log.New(stderr, "[yass] ", log.LstdFlags)
	}

	// Initialize YASS in-process instance
	inst, err := yass.Open(yass.Options{Mock: *mockFlag, Logger: instLogger})
	if err != nil {
		fmt.Fprintf(stderr, "FATAL: Cannot open YASS instance: %v\n", err)
		return 1
	}

	defer func() {
		if cErr := inst.Close(); cErr != nil {
			fmt.Fprintf(stderr, "ERROR: instance Close failed: %v\n", cErr)
			exitCode = 1
		}
	}()

	if !*jsonFlag {
		fmt.Fprintln(stdout, "================================================================")
		fmt.Fprintln(stdout, "    YASS Hardware-in-the-Loop (HIL) Validation Tool v7          ")
		fmt.Fprintln(stdout, "    Target: Yandex Station Lite (Amlogic AXG, Linux 4.9.68)     ")
		fmt.Fprintln(stdout, "================================================================")
	}

	var results []ScenarioResult
	summary := HILSummary{Total: len(toRun)}

	for _, sc := range toRun {
		if sc.StateChanging && !*allowHwFlag {
			if !*jsonFlag {
				fmt.Fprintf(stdout, "[-] SKIP Scenario [%s] %s (State-changing: requires --allow-hardware-changes)\n", sc.ID, sc.Name)
			}
			results = append(results, ScenarioResult{
				ID:            sc.ID,
				Name:          sc.Name,
				StateChanging: sc.StateChanging,
				Status:        StatusSkipped,
				DurationMS:    0,
				Details:       "Skipped: requires --allow-hardware-changes",
			})
			summary.Skipped++
			continue
		}

		if !*jsonFlag {
			fmt.Fprintf(stdout, "[*] RUN  Scenario [%s] %s ...\n", sc.ID, sc.Name)
		}
		ctx, cancel := context.WithTimeout(context.Background(), sc.Timeout)
		start := time.Now()
		status, details, runErr := sc.Run(ctx, inst)
		dur := time.Since(start)
		cancel()

		res := ScenarioResult{
			ID:            sc.ID,
			Name:          sc.Name,
			StateChanging: sc.StateChanging,
			Status:        status,
			DurationMS:    dur.Milliseconds(),
			Details:       details,
		}

		if runErr != nil {
			res.Error = runErr.Error()
			if res.Status == "" || res.Status == StatusPass {
				res.Status = StatusFail
			}
		}

		switch res.Status {
		case StatusPass:
			summary.Passed++
			if !*jsonFlag {
				fmt.Fprintf(stdout, "    PASS: %s (%v)\n", details, dur)
			}
		case StatusBlocked:
			summary.Blocked++
			if !*jsonFlag {
				fmt.Fprintf(stdout, "    BLOCKED: %s (%v)\n", details, dur)
			}
		case StatusSkipped:
			summary.Skipped++
			if !*jsonFlag {
				fmt.Fprintf(stdout, "    SKIPPED: %s (%v)\n", details, dur)
			}
		case StatusInconclusive:
			summary.Inconclusive++
			if !*jsonFlag {
				fmt.Fprintf(stdout, "    INCONCLUSIVE: %s (%v)\n", details, dur)
			}
		case StatusFail:
			fallthrough
		default:
			res.Status = StatusFail
			summary.Failed++
			if !*jsonFlag {
				if runErr != nil {
					fmt.Fprintf(stdout, "    FAIL: %v (%v)\n", runErr, dur)
				} else {
					fmt.Fprintf(stdout, "    FAIL: %s (%v)\n", details, dur)
				}
			}
		}

		results = append(results, res)
	}

	report := HILReport{
		Device:  inst.Capabilities().Model,
		Summary: summary,
		Results: results,
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		fmt.Fprintln(stdout, "\n================================================================")
		fmt.Fprintln(stdout, "                        SUMMARY                                 ")
		fmt.Fprintln(stdout, "================================================================")
		for _, r := range results {
			fmt.Fprintf(stdout, "%-12s [%s] %s (%dms)\n", r.Status, r.ID, r.Name, r.DurationMS)
		}
		fmt.Fprintf(stdout, "\nTotal: %d | Passed: %d | Failed: %d | Blocked: %d | Skipped: %d | Inconclusive: %d\n",
			summary.Total, summary.Passed, summary.Failed, summary.Blocked, summary.Skipped, summary.Inconclusive)
	}

	if summary.Failed > 0 {
		return 1
	}
	if summary.Blocked > 0 {
		return 2
	}
	if summary.Inconclusive > 0 {
		return 3
	}
	if summary.Skipped > 0 {
		return 4
	}
	return 0
}
