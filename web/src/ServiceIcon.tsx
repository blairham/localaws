import Icon, { type IconProps } from "@cloudscape-design/components/icon";

import { categoryColor, categoryIcon, type Category, type Service } from "./services";

type Size = "normal" | "medium" | "big";

/**
 * IconTile is a generic icon on a colored tile: localaws's own service and
 * category marks, not AWS's artwork.
 */
function IconTile({ name, color, size = "normal" }: { name: IconProps.Name; color: string; size?: Size }) {
  const px = size === "big" ? 32 : size === "medium" ? 28 : 22;
  return (
    <span
      aria-hidden="true"
      style={{
        display: "inline-flex",
        alignItems: "center",
        justifyContent: "center",
        flex: "none",
        width: px,
        height: px,
        borderRadius: 4,
        background: color,
      }}
    >
      <Icon name={name} size={size === "normal" ? "small" : "normal"} variant="inverted" />
    </span>
  );
}

export const ServiceIcon = ({ service, size }: { service: Service; size?: Size }) => (
  <IconTile name={service.icon} color={categoryColor[service.category]} size={size} />
);

export const CategoryIcon = ({ category, size }: { category: Category; size?: Size }) => (
  <IconTile name={categoryIcon[category]} color={categoryColor[category]} size={size} />
);
