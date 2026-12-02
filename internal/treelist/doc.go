// Package treelist implements "backupctl inventory": the versioned JSON
// Lines listing of a directory tree that the offline config editor imports.
// It replaces the inline python3 script earlier releases had the editor show
// (formerly INVENTORY_COMMAND in docs/src/domain/inventory.ts) and prints the
// same bytes, so the editor still accepts both: the same header, entry
// order, JSON spelling and limits. Only names and lstat metadata are read,
// never file contents.
//
// Allowed internal imports: none.
package treelist
