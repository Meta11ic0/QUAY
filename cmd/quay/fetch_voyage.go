package main

import (
	"fmt"
	"time"

	"example.com/quay/internal/clock"
	"example.com/quay/internal/dataset"
	"example.com/quay/internal/outdir"
	"example.com/quay/internal/source/voyage"
	"example.com/quay/internal/wire"
)

func runFetchVoyage(out string, in voyage.Input) (string, error) {
	f := &fetchRun{
		in:     fetchInput{out: out, fromMS: in.FromMS, toMS: in.ToMS, fs: outdir.OSFS{}, clock: clock.NewReal()},
		source: dataset.SourceVoyageREST,
	}
	if err := f.open(); err != nil {
		return "", err
	}
	in.Client = wire.NewClient(nil, 10*time.Second)
	in.Clock, in.Evidence, in.OutDir = f.in.clock, f.rec, out
	result, fault := voyage.Download(in)
	if result.ToMS > result.FromMS {
		f.in.fromMS, f.in.toMS = result.FromMS, result.ToMS
	}
	f.progress = fetchProgress{attempts: result.Attempts, bars: len(result.Bars)}
	if fault != nil {
		return "", f.fail(fault)
	}
	files, err := dataset.Build(dataset.BuildInput{
		Source: f.source, Market: in.Market, Instrument: in.Instrument, BaseUnit: voyage.BaseUnit, QuoteUnit: voyage.QuoteUnit,
		FromMS: result.FromMS, ToMS: result.ToMS, GapPolicy: dataset.GapPolicySparse, Bars: result.Bars,
		DuplicatesIgnored: result.Stats.DuplicatesIgnored, UnconfirmedSkipped: result.Stats.UnconfirmedSkipped,
	})
	if err != nil {
		return "", f.fail(err)
	}
	if err := f.publish(files); err != nil {
		return "", err
	}
	return fmt.Sprintf("fetched out=%s source=%s market=%s instrument=%s from=%s to=%s bars=%d requests=%d duplicates_ignored=%d unconfirmed_skipped=%d missing=%d",
		out, f.source, in.Market, in.Instrument, utcSecond(result.FromMS), utcSecond(result.ToMS), len(result.Bars),
		result.Attempts, result.Stats.DuplicatesIgnored, result.Stats.UnconfirmedSkipped, files.Meta.MissingCount), nil
}
