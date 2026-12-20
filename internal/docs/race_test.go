//go:build race

package docs_test

// raceBuild is a test binary built with -race. Its worker is built without it (see
// workerBinary), so the tests that make the engine inflate hundreds of megabytes
// would race nothing the plain run doesn't, and leave the race run to the others.
const raceBuild = true
