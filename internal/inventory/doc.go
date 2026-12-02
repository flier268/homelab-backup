// Package inventory defines the snapshot inventory models
// (_meta/inventory.json).
//
// The JSON format is fixed: snapshots made by releases up to 1.0.x (Python)
// carry inventories in it. Those releases validated them with strict
// pydantic models (no coercion, unknown keys forbidden); this package
// validates a decoded JSON tree by hand with the same accept/reject
// decisions, the same first-error location and the same message texts,
// which restore forwards to the operator.
//
// Allowed internal imports: errs.
package inventory
