import { autolinksExtension } from "@tanstack/markdown/extensions/autolinks";
import { Markdown as TanStackMarkdown } from "@tanstack/markdown/react";
import { cn } from "@/lib/cn";

const extensions = [autolinksExtension()];

// Markdown renders text a person or an assistant wrote as formatted content.
// Raw HTML in the text is never rendered: it is shown as text.
export function Markdown({
  children,
  className,
}: {
  children: string;
  className?: string;
}) {
  return (
    <div
      className={cn(
        "prose max-w-none break-words prose-sm dark:prose-invert prose-pre:bg-muted prose-pre:text-foreground",
        className,
      )}
    >
      <TanStackMarkdown allowHtml={false} extensions={extensions}>
        {children}
      </TanStackMarkdown>
    </div>
  );
}
