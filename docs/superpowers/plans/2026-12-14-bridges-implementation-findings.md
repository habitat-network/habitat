# Bridges: findings from the test implementation

Issues found while building the bridges design, to fold back into the
plans. Each entry: what we found, where, and what the plan should say.

## Before any code

1. **The plan assumes `moon` and Docker.** Neither is needed for the Go
   work, but the plan's commands (`moon run :format`, `pear:migration-diff`)
   need plain equivalents for an environment without them.
2. **`ConfigError` has a remedy and nowhere to store it.** Task 4's
   `Connection` needs a `SuspendRemedy` column.
3. **Task order.** Task 7's `Deps` names `Resolver`, which Task 8 defines.
   The type moves to Task 7.
4. **`k.SliceDone()` has no input.** `NewKit` takes one deadline; a full
   crawl needs a second, shorter one. Added `Kit.WithSliceDeadline`.
5. **`CreateConnection` cannot set the access mode.** The conformance
   suite needs it; added an options argument.
6. **`TestAdminTokenDoesNotReadBridgedSpace` pins existing behaviour**, so
   it does not fail first.
