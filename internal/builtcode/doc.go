// Package builtcode owns the identity of built code: what a run's name is and
// whether two names are equal.
//
// The installer reads the Go build ID of the program it has just compiled: the
// measure. The owner process turns the measure and the engine's digest into the
// run's name, once, and seals it in the accepted spec. The owner and each job
// host compare their own program's measure with the sealed one. Either value may instead be
// unknown, with a reason, and unknown equals nothing.
//
// Equality of two answers is byte equality of two names; an unknown answer
// equals nothing.
package builtcode
