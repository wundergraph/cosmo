import { useQueryStates } from 'nuqs';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { useAuditLogFilterOptions } from '@/hooks/use-audit-logs';
import { auditLogParams } from '@/lib/audit-log';

const EVERYTHING = 'everything';
const itemValue = (value: string) => `only:${value}`;

const FilterSelect = ({
  label,
  everything,
  notInRange,
  value,
  options,
  onChange,
}: {
  label: string;
  everything: string;
  notInRange: string;
  value: string | null;
  options: { value: string; label: string }[];
  onChange: (value: string | null) => void;
}) => {
  const isMissing = value !== null && !options.some((option) => option.value === value);

  return (
    <Select
      value={value === null ? EVERYTHING : itemValue(value)}
      onValueChange={(selected) =>
        onChange(options.find((option) => itemValue(option.value) === selected)?.value ?? null)
      }
    >
      <SelectTrigger aria-label={label} className="w-full md:w-[220px]">
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value={EVERYTHING}>{everything}</SelectItem>
        {isMissing && (
          <SelectItem value={itemValue(value)} disabled>
            {notInRange}
          </SelectItem>
        )}
        {options.map((option) => (
          <SelectItem key={option.value} value={itemValue(option.value)}>
            {option.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
};

export const AuditLogFilters = () => {
  const [{ person, agent }, setParams] = useQueryStates(auditLogParams);
  const { data } = useAuditLogFilterOptions();

  return (
    <>
      <FilterSelect
        label="Person"
        everything="All people"
        notInRange="Person with no entries in these dates"
        value={person}
        options={(data?.people ?? []).map(({ id, name }) => ({ value: id, label: name }))}
        onChange={(person) => setParams({ person, page: null })}
      />
      <FilterSelect
        label="Agent"
        everything="With and without agents"
        notInRange={agent ?? ''}
        value={agent}
        options={(data?.agentNames ?? []).map((name) => ({ value: name, label: name }))}
        onChange={(agent) => setParams({ agent, page: null })}
      />
    </>
  );
};
