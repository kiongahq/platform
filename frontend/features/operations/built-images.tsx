"use client";
import { useEffect, useState } from "react";
import { request } from "@/lib/api";
import { hasService, items } from "@/lib/types";

/** An image built through Kionga: its address by digest, and its name. */
export type BuiltImage = { value: string; label: string };

/**
 * The addresses of a project's successfully built images, for the image fields
 * of other forms. They are suggestions only: an install that builds no images,
 * or a person without access to them, simply gets none.
 */
export function useBuiltImages(identity: Parameters<typeof hasService>[0], project: string): BuiltImage[] {
  const allowed = !!project && hasService(identity, "images");
  const [found, setFound] = useState<{ project: string; images: BuiltImage[] }>({ project: "", images: [] });
  useEffect(() => {
    if (!allowed) return;
    const controller = new AbortController();
    request(`/api/v1/images?project_id=${encodeURIComponent(project)}`, { signal: controller.signal })
      .then((data) =>
        setFound({
          project,
          images: items(data)
            .filter((image) => String(image.latest_image || "").includes("@sha256:"))
            .map((image) => ({ value: image.latest_image, label: image.name })),
        }),
      )
      .catch(() => {});
    return () => controller.abort();
  }, [allowed, project]);
  // Another project's images are never offered while the new list loads.
  return allowed && found.project === project ? found.images : [];
}

/** The list behind an image input: `<input list={id}>`. */
export function BuiltImageList({ id, images }: { id: string; images: BuiltImage[] }) {
  return (
    <datalist id={id}>
      {images.map((image) => (
        <option key={image.value} value={image.value} label={image.label} />
      ))}
    </datalist>
  );
}

export const builtImagesHelp = (images: BuiltImage[]) =>
  images.length
    ? `Any image address, or one built in this project: ${images.map((image) => image.label).join(", ")}.`
    : undefined;
