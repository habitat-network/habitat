import { Avatar, AvatarImage, AvatarFallback } from "./ui/avatar";
import BoringAvatar from "boring-avatars";

export interface OrgAvatarProps {
  did: string;
  name?: string;
  avatarUrl?: string;
  size?: "default" | "sm" | "lg";
  className?: string;
}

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
        {/* size-full! beats parents that resize every descendant svg, such
            as SidebarMenuButton's [&_svg]:size-4. */}
        <BoringAvatar name={did} variant="marble" className="size-full!" />
      </AvatarFallback>
    </Avatar>
  );
}
