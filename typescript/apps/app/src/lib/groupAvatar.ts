import { AVATAR_MAX_BYTES, AVATAR_MIME_TYPES } from "internal/atgrp";

// A group's avatar: the image blob its org.atgrp.about record names. The
// browser shows it through GET /api/group-avatar, which reads the blob out
// of the group's meta space (see routes/api.group-avatar.ts).

export { AVATAR_MAX_BYTES, AVATAR_MIME_TYPES };

// groupAvatarUrl is where the browser loads org's avatar with this CID. The
// CID is in the URL, so a new avatar is a new URL and the old one can be
// cached for good.
export function groupAvatarUrl(org: string, cid: string): string {
  return `/api/group-avatar?${new URLSearchParams({ org, cid })}`;
}

// imageType reads an image's type from its first bytes, for the types an
// avatar may be: a browser's claimed type (or a file's extension) can be
// anything, and the blob is served back with the type found here.
export function imageType(bytes: Uint8Array): string | undefined {
  const starts = (sig: number[], at = 0) =>
    bytes.length >= at + sig.length && sig.every((b, i) => bytes[at + i] === b);
  if (starts([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])) {
    return "image/png";
  }
  if (starts([0xff, 0xd8, 0xff])) return "image/jpeg";
  // RIFF....WEBP
  if (starts([0x52, 0x49, 0x46, 0x46]) && starts([0x57, 0x45, 0x42, 0x50], 8)) {
    return "image/webp";
  }
  return undefined;
}

// avatarProblem says why a picked file can't be the group's avatar, or
// nothing when it can. The server checks the bytes again.
export function avatarProblem(file: {
  type: string;
  size: number;
}): string | undefined {
  if (!AVATAR_MIME_TYPES.includes(file.type)) {
    return "Choose a PNG, JPEG or WebP image.";
  }
  if (file.size > AVATAR_MAX_BYTES) {
    return "Choose an image of at most 2 MB.";
  }
  return undefined;
}
