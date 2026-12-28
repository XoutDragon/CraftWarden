//go:build !unix

package system

// NonBlocking is nothing here: there are no pipes among a folder's files.
const NonBlocking = 0
