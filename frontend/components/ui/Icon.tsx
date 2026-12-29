import type { SVGProps } from "react";
import HubOutlinedIcon from "@mui/icons-material/HubOutlined";
import SaveAsIcon from "@mui/icons-material/SaveAs";
import RocketLaunchOutlinedIcon from "@mui/icons-material/RocketLaunchOutlined";
import Inventory2OutlinedIcon from "@mui/icons-material/Inventory2Outlined";
import LanguageOutlinedIcon from "@mui/icons-material/LanguageOutlined";
import PushPinIcon from "@mui/icons-material/PushPin";
import PushPinOutlinedIcon from "@mui/icons-material/PushPinOutlined";
const materialIcons = {
  langflow: HubOutlinedIcon,
  applications: RocketLaunchOutlinedIcon,
  images: Inventory2OutlinedIcon,
  website: LanguageOutlinedIcon,
  pin: PushPinOutlinedIcon,
  pinned: PushPinIcon,
  storage: SaveAsIcon,
  bucket: SaveAsIcon,
};
// Distinct silhouettes at sidebar scale, sharing the circular nodes and routes
// of the full-size team map.
const agentMarks = {
  models: <path d="m12 2 9 5v10l-9 5-9-5V7Zm-9 5 9 5 9-5m-9 5v10M7.5 4.5l9 5" />,
  rags: (
    <>
      <path d="M12 2 2 7l10 5 10-5Z M2 12l10 5 M2 17l10 5" />
      <circle cx="17" cy="16" r="4" />
      <path d="m20 19 3 3" />
    </>
  ),
  "agent-designer": (
    <>
      <path d="M8 12h3V5h5m-5 7v7h5" />
      <circle cx="5" cy="12" r="3" />
      <rect x="16" y="2" width="6" height="6" rx="2" />
      <path d="m19 16 3 3-3 3-3-3Z" />
    </>
  ),
  "agent-definitions": (
    <>
      <path d="M12 2C6 2 2 7 2 12s4 10 10 10 10-5 10-10S18 2 12 2Z" strokeDasharray="12 3.7" />
      <ellipse cx="12" cy="12" rx="5" ry="9" transform="rotate(40 12 12)" />
      <circle cx="12" cy="12" r="1.8" fill="currentColor" />
    </>
  ),
  "agent-teams": (
    <>
      <path d="m10 7-4 8m8-8 4 8M8 18h8" />
      <circle cx="12" cy="5" r="3" />
      <circle cx="5" cy="18" r="3" />
      <circle cx="19" cy="18" r="3" />
      <circle cx="12" cy="13" r="1" fill="currentColor" />
    </>
  ),
  "team-runs": (
    <>
      <path d="M2 12h5l3-6 4 12 3-6h5M5 5a10 10 0 0 1 14 0m0 14a10 10 0 0 1-14 0" />
    </>
  ),
};

export function Icon({ name, ...props }: SVGProps<SVGSVGElement> & { name: string }) {
  if (Object.hasOwn(agentMarks, name))
    return (
      <svg
        {...props}
        data-testid={name}
        className={`material-icon agent-mark ${props.className || ""}`}
        style={{ width: 20, height: 20, ...props.style }}
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.7"
        strokeLinejoin="round"
        strokeLinecap="round"
        aria-hidden="true"
        focusable="false"
      >
        {agentMarks[name as keyof typeof agentMarks]}
      </svg>
    );
  const MaterialIcon = materialIcons[name as keyof typeof materialIcons];
  if (MaterialIcon) {
    const { color, shapeRendering, ...svgProps } = props;
    return (
      <MaterialIcon
        {...svgProps}
        htmlColor={color}
        shapeRendering={shapeRendering === undefined ? undefined : String(shapeRendering)}
        fontSize="inherit"
        className={`material-icon ${props.className || ""}`}
        style={{ width: 20, height: 20, ...props.style }}
        aria-hidden="true"
        focusable="false"
        data-storage-icon={name === "storage" || name === "bucket" ? "save-as" : undefined}
      />
    );
  }
  const alias: Record<string, string> = {
    workbench: "workspace",
    ide: "edit",
  };
  return (
    <svg
      {...props}
      className={`material-icon ${props.className || ""}`}
      viewBox="0 0 24 24"
      aria-hidden="true"
      focusable="false"
    >
      <use href={`/icons.svg#${alias[name] || name}`} />
    </svg>
  );
}
