// What a host needs. The connector's own files, and its tests, import from each other.

export {
  crawlStart,
  createSalesforceConnector,
  poll,
  syncNow,
  type SalesforceBody,
  type SalesforceOptions,
} from "./handlers.ts";
export { DEFAULT_OBJECTS } from "./objects.ts";
export {
  chooseObjects,
  ChoiceRefused,
  runFor,
  status,
  type SalesforceStatus,
} from "./schedule.ts";
export { SALESFORCE_PROVIDER } from "./source.ts";
export type { AsyncSalesforceStore } from "./store-rpc.ts";
