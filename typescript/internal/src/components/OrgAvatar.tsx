import { Avatar, AvatarImage, AvatarFallback } from "./ui/avatar";
import BoringAvatar from "boring-avatars";

export interface OrgAvatarProps {
  did: string;
  name?: string;
  avatarUrl?: string;
  size?: "default" | "sm" | "lg";
  className?: string;
}

// OrgAvatar shows a group's avatar image, or while it loads (or when the
// group has none, or it fails) one generated from the group's DID. Both fill
// the circle: the image is cropped to it, and the generated one is drawn at
// the avatar's own size.
export function OrgAvatar({
  did,
  name,
  avatarUrl,
  size = "default",
  className,
}: OrgAvatarProps) {
  return (
    <Avatar size={size} className={className}>
      <AvatarImage src={avatarUrl} alt={name || did} />
      <AvatarFallback>
        <BoringAvatar name={did} variant="marble" size="100%" />
      </AvatarFallback>
    </Avatar>
  );
}
