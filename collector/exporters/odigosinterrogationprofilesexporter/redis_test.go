package odigosinterrogationprofilesexporter

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pprofile"
	"go.uber.org/zap"

	"github.com/odigos-io/odigos/common/consts"
)

func TestInsertStacks_HSETNXAndExpire(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	// Keep TTL longer than the FastForward below so a no-op insert can prove EXPIRE is not refreshed.
	keyTTL := 5 * time.Minute
	pr := &profilesRedis{rdb: rdb, logger: zap.NewNop(), keyTTL: keyTTL}
	traceID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := []byte{9, 8, 7, 6, 5, 4, 3, 2}
	stack := profileStack{
		TraceID:    traceID,
		SpanID:     spanID,
		SampleType: "samples",
		Frames: []profileFrame{
			{FunctionName: "com.app.Root.run", FrameType: "jvm"},
			{FunctionName: "com.app.Leaf.run", FrameType: "jvm"},
		},
	}

	require.NoError(t, pr.insertStacks(context.Background(), []profileStack{stack, stack}))

	key := consts.RedisInterrogationProfileKeyPrefix + hex.EncodeToString(traceID)
	require.True(t, mr.Exists(key))
	fields, err := rdb.HGetAll(context.Background(), key).Result()
	require.NoError(t, err)
	require.Len(t, fields, 1, "identical stacks of a span must share one immutable field")

	_, wantField, err := encodeStackField(&stack)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(wantField, hex.EncodeToString(spanID)+":"))
	raw, ok := fields[wantField]
	require.True(t, ok, "field %q missing; got %v", wantField, fields)

	var blob stackBlob
	require.NoError(t, json.Unmarshal([]byte(raw), &blob))
	assert.Equal(t, "samples", blob.SampleType)
	require.Len(t, blob.Frames, 2)
	assert.Equal(t, "com.app.Root.run", blob.Frames[0].FunctionName)
	assert.Equal(t, "jvm", blob.Frames[0].FrameType)

	ttl := mr.TTL(key)
	assert.Greater(t, ttl, time.Duration(0))
	assert.LessOrEqual(t, ttl, keyTTL)

	// Second insert of the same stack does not add fields and does not refresh TTL.
	beforeTTL := mr.TTL(key)
	mr.FastForward(time.Minute)
	require.NoError(t, pr.insertStacks(context.Background(), []profileStack{stack}))
	fields, err = rdb.HGetAll(context.Background(), key).Result()
	require.NoError(t, err)
	assert.Len(t, fields, 1)
	assert.Less(t, mr.TTL(key), beforeTTL)
}

func TestInsertStacks_DifferentStacksSameSpan(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	pr := &profilesRedis{rdb: rdb, logger: zap.NewNop(), keyTTL: 2 * defaultGroupByTraceWaitDuration}
	traceID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	a := profileStack{
		TraceID: traceID, SpanID: spanID, SampleType: "samples",
		Frames: []profileFrame{{FunctionName: "com.app.A", FrameType: "jvm"}},
	}
	b := profileStack{
		TraceID: traceID, SpanID: spanID, SampleType: "samples",
		Frames: []profileFrame{{FunctionName: "com.app.B", FrameType: "jvm"}},
	}
	require.NoError(t, pr.insertStacks(context.Background(), []profileStack{a, b}))

	fields, err := rdb.HGetAll(context.Background(), consts.RedisInterrogationProfileKeyPrefix+hex.EncodeToString(traceID)).Result()
	require.NoError(t, err)
	assert.Len(t, fields, 2)
}

// testProfiles builds pprofile.Profiles of Java stacks whose samples all link to one span.
type testProfiles struct {
	pd pprofile.Profiles
	sp pprofile.ScopeProfiles
}

func newTestProfiles(traceID pcommon.TraceID, spanID pcommon.SpanID) *testProfiles {
	pd := pprofile.NewProfiles()
	dic := pd.Dictionary()
	dic.StringTable().Append("")
	dic.LinkTable().AppendEmpty()
	link := dic.LinkTable().AppendEmpty()
	link.SetTraceID(traceID)
	link.SetSpanID(spanID)
	dic.StackTable().AppendEmpty()
	dic.LocationTable().AppendEmpty()
	dic.FunctionTable().AppendEmpty()
	b := &testProfiles{pd: pd, sp: pd.ResourceProfiles().AppendEmpty().ScopeProfiles().AppendEmpty()}
	attrs := dic.AttributeTable()
	attrs.AppendEmpty()
	frameTypeAttr := attrs.AppendEmpty()
	frameTypeAttr.SetKeyStrindex(b.str(profileFrameTypeKey))
	frameTypeAttr.Value().SetStr("jvm")
	return b
}

func (b *testProfiles) str(s string) int32 {
	strs := b.pd.Dictionary().StringTable()
	strs.Append(s)
	return int32(strs.Len() - 1)
}

// stack builds a root-first Java stack and returns its stack-table index.
func (b *testProfiles) stack(rootFirst ...string) int32 {
	dic := b.pd.Dictionary()
	st := dic.StackTable().AppendEmpty()
	for i := len(rootFirst) - 1; i >= 0; i-- {
		fn := dic.FunctionTable().AppendEmpty()
		fn.SetNameStrindex(b.str(rootFirst[i]))
		loc := dic.LocationTable().AppendEmpty()
		loc.AttributeIndices().Append(1)
		loc.Lines().AppendEmpty().SetFunctionIndex(int32(dic.FunctionTable().Len() - 1))
		st.LocationIndices().Append(int32(dic.LocationTable().Len() - 1))
	}
	return int32(dic.StackTable().Len() - 1)
}

func (b *testProfiles) addProfile(sampleType string, stacks ...int32) {
	prof := b.sp.Profiles().AppendEmpty()
	prof.SetTime(pcommon.NewTimestampFromTime(time.Unix(100, 0)))
	prof.SampleType().SetTypeStrindex(b.str(sampleType))
	for _, s := range stacks {
		sample := prof.Samples().AppendEmpty()
		sample.SetStackIndex(s)
		sample.SetLinkIndex(1)
	}
}

func TestProfileStacksFrom_KeepsEveryFrame(t *testing.T) {
	b := newTestProfiles(pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}, pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8})
	const depth = 2000
	rootFirst := make([]string, depth)
	for i := range rootFirst {
		rootFirst[i] = fmt.Sprintf("void com.app.F%d.run()", i)
	}
	b.addProfile("samples", b.stack(rootFirst...))

	stacks := profileStacksFrom(b.pd)
	require.Len(t, stacks, 1)
	frames := stacks[0].Frames
	require.Len(t, frames, depth)
	assert.Equal(t, "void com.app.F0.run()", frames[0].FunctionName)
	assert.Equal(t, fmt.Sprintf("void com.app.F%d.run()", depth-1), frames[depth-1].FunctionName)
}

// roundTrips counts the requests a client sends: a single command or a whole pipeline each count once.
type roundTrips struct{ n int }

func (h *roundTrips) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *roundTrips) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.n++
		return next(ctx, cmd)
	}
}

func (h *roundTrips) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		h.n++
		return next(ctx, cmds)
	}
}

func TestInsertStacks_ManyTracesInOnePipeline(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	trips := &roundTrips{}
	rdb.AddHook(trips)
	pr := &profilesRedis{rdb: rdb, logger: zap.NewNop(), keyTTL: 2 * defaultGroupByTraceWaitDuration}

	const traces = 20
	batch := func(fn string) []profileStack {
		stacks := make([]profileStack, 0, traces)
		for i := 0; i < traces; i++ {
			stacks = append(stacks, profileStack{
				TraceID:    []byte{byte(i), 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
				SpanID:     []byte{1, 2, 3, 4, 5, 6, 7, 8},
				SampleType: "samples",
				Frames:     []profileFrame{{FunctionName: fn, FrameType: "jvm"}},
			})
		}
		return stacks
	}
	fieldsPerTrace := func() []int {
		counts := make([]int, 0, traces)
		for i := 0; i < traces; i++ {
			key := consts.RedisInterrogationProfileKeyPrefix + hex.EncodeToString([]byte{byte(i), 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
			n, err := rdb.HLen(context.Background(), key).Result()
			require.NoError(t, err)
			counts = append(counts, int(n))
		}
		return counts
	}
	all := func(n int) []int {
		out := make([]int, traces)
		for i := range out {
			out[i] = n
		}
		return out
	}

	// Redis does not have the script yet: one EVALSHA pipeline, then one EVAL pipeline.
	require.NoError(t, pr.insertStacks(context.Background(), batch("com.app.A")))
	assert.Equal(t, 2, trips.n)
	assert.Equal(t, all(1), fieldsPerTrace())

	// The script is cached now: the whole batch is one round trip.
	trips.n = 0
	require.NoError(t, pr.insertStacks(context.Background(), batch("com.app.B")))
	assert.Equal(t, 1, trips.n)
	assert.Equal(t, all(2), fieldsPerTrace())

	// Redis lost its script cache (a restart): the batch is sent again with EVAL.
	require.NoError(t, rdb.ScriptFlush(context.Background()).Err())
	trips.n = 0
	require.NoError(t, pr.insertStacks(context.Background(), batch("com.app.C")))
	assert.Equal(t, 2, trips.n)
	assert.Equal(t, all(3), fieldsPerTrace())
}

// A span's end event and its on-CPU samples arrive in the same profiler report.
// The event stack is written first and must not hide the samples.
func TestProfileStacksFrom_EventAndSamplesSameSpanSameReport(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	traceID := pcommon.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := pcommon.SpanID{1, 2, 3, 4, 5, 6, 7, 8}

	b := newTestProfiles(traceID, spanID)
	eventStack := b.stack("void com.app.Api.handle()", "void com.app.Service.run()")
	cpuStackA := b.stack("void com.app.Api.handle()", "void com.app.Service.run()", "void com.app.Scorer.score()")
	cpuStackB := b.stack("void com.app.Api.handle()", "void com.app.Service.run()", "void com.app.Renderer.render()")
	b.addProfile("events", eventStack)
	b.addProfile("samples", cpuStackA, cpuStackB, cpuStackA)

	stacks := profileStacksFrom(b.pd)
	require.Len(t, stacks, 4)

	pr := &profilesRedis{rdb: rdb, logger: zap.NewNop(), keyTTL: 2 * defaultGroupByTraceWaitDuration}
	require.NoError(t, pr.insertStacks(context.Background(), stacks))

	fields, err := rdb.HGetAll(context.Background(), consts.RedisInterrogationProfileKeyPrefix+hex.EncodeToString(traceID[:])).Result()
	require.NoError(t, err)
	byType := map[string]int{}
	for _, raw := range fields {
		var blob stackBlob
		require.NoError(t, json.Unmarshal([]byte(raw), &blob))
		byType[blob.SampleType]++
	}
	assert.Equal(t, map[string]int{"events": 1, "samples": 2}, byType,
		"each distinct stack of the span is kept; the repeated on-CPU stack collapses")
}

func TestInsertStacks_DropsWhenTraceHashFull(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	pr := &profilesRedis{rdb: rdb, logger: zap.NewNop(), keyTTL: 2 * defaultGroupByTraceWaitDuration}
	traceID := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	stacks := make([]profileStack, 0, redisMaxStacksPerTrace+10)
	for i := 0; i < redisMaxStacksPerTrace+10; i++ {
		stacks = append(stacks, profileStack{
			TraceID:    traceID,
			SpanID:     spanID,
			SampleType: "samples",
			Frames:     []profileFrame{{FunctionName: fmt.Sprintf("com.app.F%d", i), FrameType: "jvm"}},
		})
	}
	require.NoError(t, pr.insertStacks(context.Background(), stacks))

	n, err := rdb.HLen(context.Background(), consts.RedisInterrogationProfileKeyPrefix+hex.EncodeToString(traceID)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(redisMaxStacksPerTrace), n)

	// Re-inserting an existing field is a no-op and must not evict or grow.
	require.NoError(t, pr.insertStacks(context.Background(), []profileStack{stacks[0]}))
	n, err = rdb.HLen(context.Background(), consts.RedisInterrogationProfileKeyPrefix+hex.EncodeToString(traceID)).Result()
	require.NoError(t, err)
	assert.Equal(t, int64(redisMaxStacksPerTrace), n)
}
