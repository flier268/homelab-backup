// Package inventory replaces homelab_backup/inventory_models.py.
//
// Snapshot inventory models (_meta/inventory.json). The JSON format is fixed
// (PLAN.md rule 2). The Python models are pydantic models with strict=True,
// frozen=True and extra='forbid'; this package validates a decoded JSON tree
// by hand with the same accept/reject decisions, the same first-error
// location and the same pydantic message texts that restore_inventory.py
// forwards to the operator.
//
// Allowed internal imports: errs.
package inventory
