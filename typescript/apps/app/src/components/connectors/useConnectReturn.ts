import { useQueryClient } from "@tanstack/react-query";
import { toast } from "internal/components/ui";
import { useEffect, useRef } from "react";
import { returnFrom, type ConnectReturn } from "@/lib/connectReturn";

// useConnectReturn is for a connector that reads with members' own
// connections. Back from pear's connection page it says how it went, once,
// and reads the member's connection again.
export function useConnectReturn({
  org,
  source,
  provider,
  name,
  returned,
  onReturnHandled,
}: {
  org: string;
  source: "notion" | "salesforce";
  provider: string;
  name: string;
  returned?: ConnectReturn;
  onReturnHandled?: () => void;
}) {
  const queryClient = useQueryClient();
  const handled = useRef(false);
  useEffect(() => {
    const outcome = returnFrom(returned, provider);
    if (!outcome || handled.current) return;
    handled.current = true;
    if (outcome.error) {
      toast.add({
        type: "error",
        title: `Couldn't connect ${name}`,
        description: outcome.error,
      });
    } else {
      toast.add({
        type: "success",
        title: `${name} connected`,
        description: `Your ${name} connection is ready.`,
      });
    }
    void queryClient.invalidateQueries({
      queryKey: ["connectors", source, org],
    });
    onReturnHandled?.();
  }, [returned, org, source, provider, name, queryClient, onReturnHandled]);
}
