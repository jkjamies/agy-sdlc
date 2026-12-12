import * as Switch from "@radix-ui/react-switch";

interface SetupSwitchProps {
  id?: string;
  checked: boolean;
  disabled?: boolean;
  label: string;
  onCheckedChange: (checked: boolean) => void;
}

export function SetupSwitch({
  id,
  checked,
  disabled,
  label,
  onCheckedChange,
}: SetupSwitchProps) {
  return (
    <Switch.Root
      id={id}
      checked={checked}
      disabled={disabled}
      onCheckedChange={onCheckedChange}
      aria-label={label}
      className="switch-root"
    >
      <Switch.Thumb className="switch-thumb" />
    </Switch.Root>
  );
}
