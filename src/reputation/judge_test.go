package reputation

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func day(n int) time.Time {
	return time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).AddDate(0, 0, n)
}

func TestJudge_NoHistoryIsNothing(t *testing.T) {
	assert.Equal(t, StateNothing, Judge(nil, day(0)))
	assert.Equal(t, StateNothing, Judge(&Upstream{}, day(0)))
}

func TestJudge_OneReachedSessionIsWorked(t *testing.T) {
	u := &Upstream{Sessions: []Session{{Start: day(0), Reached: true}}}
	assert.Equal(t, StateWorked, Judge(u, day(1)))
}

func TestJudge_OneUnreachedSessionIsNothing(t *testing.T) {
	u := &Upstream{Sessions: []Session{{Start: day(0)}}}
	assert.Equal(t, StateNothing, Judge(u, day(1)))
}

func TestJudge_ThreeUnreachedOnOneDayIsNothing(t *testing.T) {
	u := &Upstream{Sessions: []Session{
		{Start: day(0)},
		{Start: day(0).Add(time.Hour)},
		{Start: day(0).Add(2 * time.Hour)},
	}}
	assert.Equal(t, StateNothing, Judge(u, day(1)))
}

func TestJudge_ThreeUnreachedOnTwoDaysIsAvoid(t *testing.T) {
	u := &Upstream{Sessions: []Session{
		{Start: day(0)},
		{Start: day(0).Add(time.Hour)},
		{Start: day(1)},
	}}
	assert.Equal(t, StateAvoid, Judge(u, day(2)))
}

func TestJudge_AnOlderReachedSessionDoesNotMaskTheNewestThree(t *testing.T) {
	u := &Upstream{Sessions: []Session{
		{Start: day(0), Reached: true},
		{Start: day(1)},
		{Start: day(1).Add(time.Hour)},
		{Start: day(2)},
	}}
	assert.Equal(t, StateAvoid, Judge(u, day(3)))
}

func TestJudge_ReachedInTheNewestThreeIsNotAvoid(t *testing.T) {
	u := &Upstream{Sessions: []Session{
		{Start: day(0)},
		{Start: day(1)},
		{Start: day(2), Reached: true},
	}}
	assert.Equal(t, StateWorked, Judge(u, day(3)))
}

func TestJudge_OldSessionsFallOutsideTheWindow(t *testing.T) {
	u := &Upstream{Sessions: []Session{
		{Start: day(-120)},
		{Start: day(-119)},
		{Start: day(-118)},
	}}
	assert.Equal(t, StateNothing, Judge(u, day(0)))
}

func TestJudge_UnservedPackagesWeighMore(t *testing.T) {
	u := &Upstream{
		Sessions: []Session{{Start: day(0), Reached: true}},
		Packages: []Package{
			{At: day(0), PaidSats: 100, Served: true, Over: true},
			{At: day(1), PaidSats: 200, Served: false, Over: true},
		},
	}
	assert.Equal(t, StateAvoid, Judge(u, day(2)))
}

func TestJudge_ServedPackagesOutweighUnserved(t *testing.T) {
	u := &Upstream{
		Sessions: []Session{{Start: day(0), Reached: true}},
		Packages: []Package{
			{At: day(0), PaidSats: 300, Served: true, Over: true},
			{At: day(1), PaidSats: 200, Served: false, Over: true},
		},
	}
	assert.Equal(t, StateWorked, Judge(u, day(2)))
}

func TestJudge_EqualWeightsAreNotAvoid(t *testing.T) {
	u := &Upstream{
		Sessions: []Session{{Start: day(0), Reached: true}},
		Packages: []Package{
			{At: day(0), PaidSats: 100, Served: true, Over: true},
			{At: day(1), PaidSats: 100, Served: false, Over: true},
		},
	}
	assert.Equal(t, StateWorked, Judge(u, day(2)))
}

func TestJudge_PackagesNotOverAreNotJudged(t *testing.T) {
	u := &Upstream{
		Sessions: []Session{{Start: day(0), Reached: true}},
		Packages: []Package{
			{At: day(0), PaidSats: 100, Served: true, Over: true},
			{At: day(1), PaidSats: 1000, Served: false, Over: false},
		},
	}
	assert.Equal(t, StateWorked, Judge(u, day(2)))
}

func TestJudge_OldPackagesFallOutsideTheWindow(t *testing.T) {
	u := &Upstream{
		Sessions: []Session{{Start: day(0), Reached: true}},
		Packages: []Package{
			{At: day(-120), PaidSats: 100, Served: false, Over: true},
		},
	}
	assert.Equal(t, StateWorked, Judge(u, day(0)))
}

func TestJudge_UnservedWeightUsesSatsNotCount(t *testing.T) {
	u := &Upstream{
		Sessions: []Session{{Start: day(0), Reached: true}},
		Packages: []Package{
			{At: day(0), PaidSats: 1000, Served: true, Over: true},
			{At: day(1), PaidSats: 10, Served: false, Over: true},
			{At: day(1), PaidSats: 10, Served: false, Over: true},
		},
	}
	assert.Equal(t, StateWorked, Judge(u, day(2)), "two unserved packages of 10 sat weigh less than one served of 1000")
}
