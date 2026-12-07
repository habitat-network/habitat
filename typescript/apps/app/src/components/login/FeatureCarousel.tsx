import { useEffect, useState } from "react";
import { cn } from "@/lib/cn";

type Slide = {
  title: string;
  description: string;
  badge?: string;
  /** Optional illustration; drop an asset path in here once it exists. */
  image?: string;
};

const SLIDES: Slide[] = [
  {
    title: "Collaborate in a shared drive",
    description:
      "Docs and files live with your group, stored in open formats you can take anywhere.",
  },
  {
    title: "Connect your agents",
    description:
      "Give your group shared context with Habitat MCP Gateway and your drive.",
  },
  {
    title: "Build apps for your group",
    description:
      "Create new apps on your group's data and share them with the whole team.",
    badge: "Coming soon",
  },
];

const ROTATE_MS = 15000;

export function FeatureCarousel() {
  const [active, setActive] = useState(0);
  const [paused, setPaused] = useState(false);

  useEffect(() => {
    if (paused) return;
    const id = window.setTimeout(
      () => setActive((i) => (i + 1) % SLIDES.length),
      ROTATE_MS,
    );
    return () => window.clearTimeout(id);
  }, [active, paused]);

  return (
    <section
      aria-roledescription="carousel"
      aria-label="What you can do with Habitat"
      className="w-full max-w-sm"
      onMouseEnter={() => setPaused(true)}
      onMouseLeave={() => setPaused(false)}
      onFocus={() => setPaused(true)}
      onBlur={() => setPaused(false)}
    >
      {/* Stack every slide in one grid cell so the banner takes the height of
          the tallest slide and doesn't jump as it rotates. */}
      <div className="grid">
        {SLIDES.map((slide, i) => (
          <div
            key={slide.title}
            role="group"
            aria-roledescription="slide"
            aria-label={`${i + 1} of ${SLIDES.length}`}
            aria-hidden={i !== active}
            className={cn(
              "col-start-1 row-start-1 flex flex-col items-center gap-2 text-center transition-opacity duration-500 motion-reduce:transition-none",
              i === active ? "opacity-100" : "pointer-events-none opacity-0",
            )}
          >
            {slide.image && (
              <img
                src={slide.image}
                alt=""
                className="mb-2 aspect-video w-full rounded-lg object-cover"
              />
            )}
            <h2 className="flex items-center gap-2 text-sm font-medium">
              {slide.title}
              {slide.badge && (
                <span className="rounded-full bg-muted px-2 py-0.5 text-xs font-normal text-muted-foreground">
                  {slide.badge}
                </span>
              )}
            </h2>
            <p className="text-sm text-muted-foreground">{slide.description}</p>
          </div>
        ))}
      </div>
      <div className="mt-4 flex justify-center gap-1.5">
        {SLIDES.map((slide, i) => (
          <button
            key={slide.title}
            type="button"
            aria-label={`Show slide ${i + 1}: ${slide.title}`}
            aria-current={i === active}
            onClick={() => setActive(i)}
            className={cn(
              "h-1.5 rounded-full transition-all",
              i === active
                ? "w-4 bg-foreground/60"
                : "w-1.5 bg-foreground/20 hover:bg-foreground/40",
            )}
          />
        ))}
      </div>
    </section>
  );
}
